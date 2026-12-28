package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

//go:embed ui/*
var ui embed.FS

func fail(w http.ResponseWriter, e error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(400)
	json.NewEncoder(w).Encode(M{"error": e.Error()})
}

type input struct {
	Rounds, Minutes, Limit, Before, After             int
	Carry                                             bool
	ID, Text, Key, Op, Alias, Base, Query, Cursor, Mode string
	Project                                           Project
	Expected                                          *RelinkExpect
	Config                                            Settings
	Remove                                            bool
	Memory                                            Entry
	Run                                               Run
}

func (a *App) state() M {
	var draft string
	var synced int64
	nodes := M{}
	var remote []Receipt
	a.load("config", "draft", &draft)
	a.load("config", "synced", &synced)
	a.load("config", "nodes", &nodes)
	a.load("config", "remote", &remote)
	nodes["local"] = a.localInfo()
	runs := entries[Run](a, "runs")
	sort.Slice(runs, func(i, j int) bool { return runs[i].At > runs[j].At })
	rows, hasOlder := a.latestMessages(defaultLatestLimit)
	return M{"loops": entries[Loop](a, "loops"), "projects": entries[Project](a, "projects"), "config": a.settings(), "messages": rows, "hasOlderMessages": hasOlder, "memory": entries[Entry](a, "memory"), "runs": runs, "progress": a.progressSnapshot(), "templates": entries[Run](a, "templates"), "draft": draft, "nodes": nodes, "synced": synced, "remote": remote, "aliases": aliases(), "dir": a.dir}
}
func (a *App) api(ctx context.Context, op string, q input) (any, error) {
	switch op {
	case "project":
		return true, a.project(q.Project, q.Remove)
	case "previewRelink":
		return a.previewRelink(q.Project)
	case "relinkProject":
		if q.Expected == nil {
			return nil, errors.New("该项目配置已变更，当前预览已失效，请重新预览后再确认")
		}
		return true, a.relinkProject(q.Project, *q.Expected)
	case "browse":
		return browse()
	case "diagnose":
		return a.diagnose(ctx), nil
	case "state":
		return a.state(), nil
	case "history":
		return a.searchHistory(q.Query, q.Cursor, q.Limit), nil
	case "messageWindow":
		return a.messageWindow(q.Mode, q.ID, q.Cursor, q.Before, q.After, q.Limit)
	case "draft":
		if len(q.Text) > 128000 {
			return nil, errors.New("草稿太长")
		}
		return true, a.save("config", "draft", q.Text)
	case "remember":
		return a.remember(q.Memory)
	case "forget":
		return true, a.del("memory", q.ID)
	case "deleteMessage":
		a.guard.Lock()
		defer a.guard.Unlock()
		if a.chat != nil {
			return nil, errors.New("请先停止回复")
		}
		return true, a.del("messages", q.ID)
	case "stop":
		a.guard.Lock()
		defer a.guard.Unlock()
		if a.chat != nil {
			a.chat()
		}
		return true, nil
	case "configure":
		a.guard.Lock()
		defer a.guard.Unlock()
		if a.chat != nil {
			return nil, errors.New("请等本轮回复结束")
		}
		if e := a.configure(q.Config, strings.TrimSpace(q.Key), q.Remove); e != nil {
			return nil, e
		}
		return a.settings(), nil
	case "configureApi":
		a.guard.Lock()
		defer a.guard.Unlock()
		if a.chat != nil {
			return nil, errors.New("请等本轮回复结束")
		}
		if e := a.configureAPI(q.Config, strings.TrimSpace(q.Key)); e != nil {
			return nil, e
		}
		return a.settings(), nil
	case "clearKey":
		a.guard.Lock()
		defer a.guard.Unlock()
		if a.chat != nil {
			return nil, errors.New("请等本轮回复结束")
		}
		if e := a.clearKey(); e != nil {
			return nil, e
		}
		return a.settings(), nil
	case "configureGeneral":
		a.guard.Lock()
		defer a.guard.Unlock()
		if a.chat != nil {
			return nil, errors.New("请等本轮回复结束")
		}
		if e := a.configureGeneral(q.Config); e != nil {
			return nil, e
		}
		return a.settings(), nil
	case "models":
		return a.models(ctx, q.Base, q.Key)
	case "connectSsh":
		return a.connectSSH(ctx, q.Alias)
	case "disconnectSsh":
		if e := a.disconnectSSH(); e != nil {
			return nil, e
		}
		return a.settings(), nil
	case "sync":
		return true, a.syncRemote(ctx)
	case "runs":
		return entries[Run](a, "runs"), nil
	case "remote":
		if !keyRE.MatchString(q.ID) || (q.Op != "show" && q.Op != "cancel" && q.Op != "resume") {
			return nil, errors.New("请求无效")
		}
		var v Receipt
		alias := a.settings().Alias
		if alias != q.Alias {
			return nil, errors.New("控制端已变更")
		}
		e := a.rpc(ctx, alias, M{"op": q.Op, "key": q.ID}, &v)
		return v, e
	case "loop":
		return a.queueLoop(q.Run, q.Rounds, q.Minutes, q.Carry)
	case "stoploop":
		return true, a.endLoop(q.ID)
	case "activity":
		return M{"loops": entries[Loop](a, "loops"), "runs": entries[Run](a, "runs"), "progress": a.progressSnapshot()}, nil
	case "start":
		return a.start(q.Run)
	case "previewRetry":
		return a.previewRetry(q.ID)
	case "retryFailed":
		return a.retryFailed(q.ID, q.Key, q.Text)
	case "control":
		return true, a.control(q.ID, q.Op)
	case "template":
		if e := checkRun(&q.Run); e != nil {
			return nil, e
		}
		v := Run{Title: q.Run.Title, Steps: q.Run.Steps, ID: id(), At: now()}
		return v, a.save("templates", v.ID, v)
	case "dropTemplate":
		return true, a.del("templates", q.ID)
	case "export":
		file := filepath.Join(a.dir, "Fleet-"+time.Now().Format("20060102-150405")+"-"+id()[:4]+".json")
		data, e := json.MarshalIndent(M{"messages": entries[Entry](a, "messages"), "memory": entries[Entry](a, "memory"), "templates": entries[Run](a, "templates")}, "", "  ")
		if e != nil {
			return nil, e
		}
		return file, os.WriteFile(file, data, 0600)
	case "folder":
		return true, openFolder(a.dir)
	}
	return nil, errors.New("未知操作")
}
func (a *App) handler() http.Handler {
	mime.AddExtensionType(".js", "text/javascript; charset=utf-8")
	mime.AddExtensionType(".css", "text/css; charset=utf-8")
	mime.AddExtensionType(".svg", "image/svg+xml")
	files, _ := fs.Sub(ui, "ui")
	static := http.FileServer(http.FS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != a.host {
			http.Error(w, "Denied", 403)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			static.ServeHTTP(w, r)
			return
		}
		if r.Method != "POST" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Fleet")), []byte(a.token)) != 1 || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+a.host) {
			http.Error(w, "Denied", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		var q input
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			fail(w, errors.New("输入格式或大小不正确"))
			return
		}
		op := strings.TrimPrefix(r.URL.Path, "/api/")
		if op == "chat" {
			a.chatHTTP(w, r, q.Text)
			return
		}
		out, e := a.api(r.Context(), op, q)
		if e != nil {
			fail(w, e)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
}
func main() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if activateExisting() {
		return
	}
	dir := appDir()
	a, e := openApp(dir)
	if e != nil {
		alert("无法打开本地数据库，可能已有实例在运行。" + e.Error())
		return
	}
	defer a.close()
	listener, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		alert(e.Error())
		return
	}
	a.host = listener.Addr().String()
	srv := http.Server{Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 45 * time.Second}
	go srv.Serve(listener)
	showApp(a, "http://"+a.host+"/#"+a.token)
	a.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
}
