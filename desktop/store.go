package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type M map[string]any
type Settings struct {
	Alias, Base, Model, Chat, Persona, Theme, LocalAgent string
	Recent                                               int
	Recall, ShareStatus, Startup, Tray, HasKey           bool
}
type Entry struct {
	ID, Role, Text, Model, State string
	At                           int64
	Pinned                       bool
	RunID                        string    `json:",omitempty"`
	Brief                        *RunBrief `json:",omitempty"`
}
type App struct {
	db          *bolt.DB
	dir         string
	token, host string
	guard       sync.Mutex
	chat        context.CancelFunc
	chatTimeout time.Duration

	workers      map[string]context.CancelFunc
	loops        map[string]context.CancelFunc
	loopProjects map[string]map[string]bool
	loopUnit     time.Duration
	loopPoll     time.Duration
	local        sync.Mutex
	localActive  map[uint64]localExecLock
	localSeq     uint64
	progressMu   sync.Mutex
	progress     map[string]StepProgress
	syncer       sync.Mutex
	quit    context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
}

func id() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func now() int64 { return time.Now().UnixMilli() }
func openApp(dir string) (*App, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	db, e := bolt.Open(filepath.Join(dir, "fleet.db"), 0600, &bolt.Options{Timeout: 300 * time.Millisecond})
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{db: db, dir: dir, token: id() + id(), loops: map[string]context.CancelFunc{}, loopProjects: map[string]map[string]bool{}, workers: map[string]context.CancelFunc{}, localActive: map[uint64]localExecLock{}, progress: map[string]StepProgress{}, quit: ctx, stop: cancel}
	e = db.Update(func(t *bolt.Tx) error {
		for _, name := range []string{"config", "messages", "memory", "runs", "templates", "projects", "loops", "briefs"} {
			if _, e := t.CreateBucketIfNotExists([]byte(name)); e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		db.Close()
		return nil, e
	}
	for _, l := range entries[Loop](a, "loops") {
		if l.State == "running" || l.State == "queued" {
			l.State = "cancelled"
			l.Next = 0
			l.Reason = "上次退出后已停止，未补派任务"
			a.save("loops", l.ID, l)
		}
	}
	for _, m := range entries[Entry](a, "messages") {
		if m.State == "streaming" || m.State == "pending" {
			m.State = "interrupted"
			a.save("messages", m.ID, m)
		}
	}
	for _, r := range entries[Run](a, "runs") {
		if r.State == "running" || r.State == "queued" {
			r.State = "uncertain"
			r.Error = "上次退出时尚未确认结果，可核对远端回执。"
			a.recordRunBrief(&r)
		}
	}
	return a, nil
}
func (a *App) close() { a.stop(); a.guard.Lock(); a.guard.Unlock(); a.wg.Wait(); a.db.Close() }
func (a *App) load(bucket, key string, out any) bool {
	return a.db.View(func(t *bolt.Tx) error {
		v := t.Bucket([]byte(bucket)).Get([]byte(key))
		if v == nil {
			return errors.New("missing")
		}
		return json.Unmarshal(v, out)
	}) == nil
}
func (a *App) save(bucket, key string, val any) error {
	v, e := json.Marshal(val)
	if e != nil {
		return e
	}
	return a.db.Update(func(t *bolt.Tx) error { return t.Bucket([]byte(bucket)).Put([]byte(key), v) })
}
func (a *App) del(bucket, key string) error {
	return a.db.Update(func(t *bolt.Tx) error { return t.Bucket([]byte(bucket)).Delete([]byte(key)) })
}
func entries[T any](a *App, b string) []T {
	rows := []T{}
	a.db.View(func(t *bolt.Tx) error {
		return t.Bucket([]byte(b)).ForEach(func(_, v []byte) error {
			var row T
			if json.Unmarshal(v, &row) == nil {
				rows = append(rows, row)
			}
			return nil
		})
	})
	return rows
}
func (a *App) entry(bucket, role, text string) (Entry, error) {
	var m Entry
	e := a.db.Update(func(t *bolt.Tx) error {
		b := t.Bucket([]byte(bucket))
		seq, e := b.NextSequence()
		if e != nil {
			return e
		}
		m = Entry{ID: fmt.Sprintf("%016d", seq), Role: role, Text: text, At: now()}
		v, _ := json.Marshal(m)
		return b.Put([]byte(m.ID), v)
	})
	return m, e
}
func (a *App) settings() Settings {
	s := Settings{Chat: "guide", LocalAgent: "claude", Recent: 16, Recall: true, Tray: true, Theme: "light", Persona: "你是我的私人助理。用自然、温柔的中文沟通，回答简洁。说明你能核实的结果，缺少信息时直接说。"}
	a.load("config", "settings", &s)
	var secret []byte
	s.HasKey = a.load("config", "secret", &secret) && len(secret) > 0
	return s
}
var protectData = protect

func (a *App) configure(s Settings, key string, remove bool) error {
	old := a.settings()
	s.Alias = strings.TrimSpace(s.Alias)
	s.Model = strings.TrimSpace(s.Model)
	s.Base = strings.TrimRight(strings.TrimSpace(s.Base), "/")
	if s.Alias != "" && !hostName.MatchString(s.Alias) {
		return errors.New("请填 SSH 别名或 user@host，不要附加命令参数")
	}
	if s.Recent < 2 || s.Recent > 64 || len(s.Persona) > 12000 {
		return errors.New("最近消息数量为 2 到 64 条")
	}
	if s.Base != "" {
		if e := checkURL(s.Base); e != nil {
			return e
		}
	}
	if s.Chat == "api" && (s.Base == "" || s.Model == "") {
		return errors.New("请填写兼容接口地址和模型名")
	}
	if s.Chat != "api" && s.Chat != "guide" && s.Chat != "local" {
		return errors.New("不支持该聊天方式")
	}
	if s.Theme != "dark" && s.Theme != "light" {
		return errors.New("未知主题")
	}
	if old.Base != s.Base && old.HasKey && key == "" && !remove {
		return errors.New("更换服务地址时请重新填写密钥，或先清除旧密钥")
	}
	var cipher []byte
	var e error
	if key != "" {
		cipher, e = protectData([]byte(key), true)
		if e != nil {
			return errors.New("Windows 密钥保护不可用")
		}
	}
	if old.Startup != s.Startup {
		if e = setStartup(s.Startup); e != nil {
			return e
		}
	}
	s.HasKey = false
	e = a.db.Update(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("config"))
		if remove || key != "" {
			if e := b.Delete([]byte("secret")); e != nil {
				return e
			}
		}
		if key != "" {
			data, _ := json.Marshal(cipher)
			if e := b.Put([]byte("secret"), data); e != nil {
				return e
			}
		}
		if old.Alias != s.Alias {
			b.Delete([]byte("nodes"))
			b.Delete([]byte("synced"))
			b.Delete([]byte("remote"))
		}
		data, _ := json.Marshal(s)
		return b.Put([]byte("settings"), data)
	})
	if e != nil && old.Startup != s.Startup {
		setStartup(old.Startup)
	}
	return e
}

func (a *App) configureAPI(s Settings, key string) error {
	old := a.settings()
	base := strings.TrimRight(strings.TrimSpace(s.Base), "/")
	model := strings.TrimSpace(s.Model)
	chat := strings.TrimSpace(s.Chat)
	localAgent := strings.TrimSpace(s.LocalAgent)
	if localAgent == "" {
		localAgent = old.LocalAgent
	}
	if chat != "api" && chat != "guide" && chat != "local" {
		return errors.New("不支持该聊天方式")
	}
	if !isNative(localAgent) {
		return errors.New("不支持的本机 Agent")
	}
	if base != "" {
		if e := checkURL(base); e != nil {
			return e
		}
	}
	if chat == "api" && (base == "" || model == "") {
		return errors.New("请填写兼容接口地址和模型名")
	}
	if old.Base != base && old.HasKey && key == "" {
		return errors.New("更换服务地址时请重新填写密钥，或先清除旧密钥")
	}
	var cipher []byte
	var e error
	if key != "" {
		cipher, e = protectData([]byte(key), true)
		if e != nil {
			return errors.New("Windows 密钥保护不可用")
		}
	}
	next := old
	next.Chat = chat
	next.LocalAgent = localAgent
	next.Base = base
	next.Model = model
	next.HasKey = false
	return a.db.Update(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("config"))
		if key != "" {
			data, _ := json.Marshal(cipher)
			if e := b.Put([]byte("secret"), data); e != nil {
				return e
			}
		}
		data, _ := json.Marshal(next)
		return b.Put([]byte("settings"), data)
	})
}

func (a *App) clearKey() error {
	return a.del("config", "secret")
}

func (a *App) configureGeneral(s Settings) error {
	old := a.settings()
	if s.Recent < 2 || s.Recent > 64 || len(s.Persona) > 12000 {
		return errors.New("最近消息数量为 2 到 64 条")
	}
	if s.Theme != "dark" && s.Theme != "light" {
		return errors.New("未知主题")
	}
	if old.Startup != s.Startup {
		if e := setStartup(s.Startup); e != nil {
			return e
		}
	}
	next := old
	next.Persona = s.Persona
	next.Recent = s.Recent
	next.Theme = s.Theme
	next.Recall = s.Recall
	next.ShareStatus = s.ShareStatus
	next.Tray = s.Tray
	next.Startup = s.Startup
	next.HasKey = false
	e := a.save("config", "settings", next)
	if e != nil && old.Startup != s.Startup {
		setStartup(old.Startup)
	}
	return e
}
func (a *App) remember(m Entry) (Entry, error) {
	m.Text = strings.TrimSpace(m.Text)
	if m.Text == "" || len([]rune(m.Text)) > 2000 {
		return m, errors.New("每条记忆需要 1 到 2000 字")
	}
	if m.ID == "" {
		for _, v := range entries[Entry](a, "memory") {
			if v.Text == m.Text {
				return v, nil
			}
		}
		v, e := a.entry("memory", "memory", m.Text)
		if e != nil {
			return v, e
		}
		m.ID = v.ID
	} else {
		var old Entry
		if !a.load("memory", m.ID, &old) {
			return m, errors.New("记忆已不存在")
		}
	}
	m.At = now()
	m.Role = "memory"
	m.State = ""
	m.Model = ""
	return m, a.save("memory", m.ID, m)
}
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
