package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var hostName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@-]{0,180}$`)
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,48}$`)
var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:#-]{0,120}$`)
var keyRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
var adapterRE = regexp.MustCompile(`^local\.[a-z][a-z0-9_-]{0,31}$`)
var native = []string{"agy", "claude", "codex", "opencode"}

func isNative(s string) bool {
	for _, x := range native {
		if x == s {
			return true
		}
	}
	return false
}

type Step struct {
	Name, Node, Agent, Action, Model, Mode, Project, Prompt string
	Timeout                                                 int
	After, Include                                          []string
}
type Result struct {
	State, Output, Node, Agent string
	Started, Checked           int64
	ExecID                     string `json:",omitempty"`
	ReusedFrom                 string `json:",omitempty"`
	Workdir                    string `json:",omitempty"`
}
type Run struct {
	ID, Title, Alias, Remote, State, Error string
	At, Updated                            int64
	Steps                                  []Step
	Results                                map[string]Result
	LoopID                                 string            `json:",omitempty"`
	BriefedState                           string            `json:",omitempty"`
	RetryOf                                string            `json:",omitempty"`
	RetryFingerprint                       string            `json:",omitempty"`
	ProjectPaths                           map[string]string `json:",omitempty"`
}
type Receipt struct {
	Run   string
	Steps map[string]Result
}
type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	n := len(p)
	if n > l.max {
		p = p[n-l.max:]
	}
	if x := l.Len() + len(p) - l.max; x > 0 {
		l.Next(x)
	}
	l.Buffer.Write(p)
	return n, nil
}
func (l *limited) ReadFrom(r io.Reader) (int64, error) { return io.Copy(struct{ io.Writer }{l}, r) }

func aliases() []string {
	dir, _ := os.UserHomeDir()
	buf, _ := os.ReadFile(filepath.Join(dir, ".ssh", "config"))
	out := []string{}
	for _, line := range strings.Split(string(buf), "\n") {
		xs := strings.Fields(line)
		if len(xs) > 1 && strings.EqualFold(xs[0], "host") {
			for _, v := range xs[1:] {
				if strings.HasPrefix(v, "#") {
					break
				}
				if hostName.MatchString(v) {
					out = append(out, v)
				}
			}
		}
	}
	return out
}
func findCLI(a string) string {
	if !isNative(a) {
		return ""
	}
	path, e := exec.LookPath(a)
	if e == nil && filepath.IsAbs(path) {
		return path
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{".local/bin", ".opencode/bin", ".antigravity/bin"} {
		if v, e := exec.LookPath(filepath.Join(home, p, a)); e == nil && filepath.IsAbs(v) {
			return v
		}
	}
	return ""
}
func localNode() M {
	found := []string{}
	for _, v := range native {
		if findCLI(v) != "" {
			found = append(found, v)
		}
	}
	_, e := exec.LookPath("ssh")
	return M{"agents": found, "projects": []string{"desk"}, "editable": M{"desk": false}, "os": runtime.GOOS, "arch": runtime.GOARCH, "cores": runtime.NumCPU(), "ssh": e == nil}
}
func (a *App) rpc(ctx context.Context, alias string, request M, out any) error {
	if !hostName.MatchString(alias) {
		return errors.New("先在设置中选择控制端的 SSH 别名")
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=7", "-o", "StrictHostKeyChecking=yes", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "-o", "ForwardX11=no", alias, "cd /opt/iis-fleet && python3 desktop_bridge.py")
	quiet(cmd)
	data, e := json.Marshal(request)
	if e != nil {
		return e
	}
	cmd.Stdin = bytes.NewReader(data)
	outbuf := &limited{max: 16 << 20}
	errbuf := &limited{max: 8192}
	cmd.Stdout = outbuf
	cmd.Stderr = errbuf
	if e = cmd.Run(); e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := errbuf.String()
		for _, k := range []string{"HOST IDENTIFICATION HAS CHANGED", "Host key verification failed", "Permission denied", "Could not resolve hostname", "Connection timed out", "Connection refused", "No such file"} {
			if strings.Contains(err, k) {
				return fmt.Errorf("控制端连接失败 · %s", k)
			}
		}
		return errors.New("无法连接控制端，请检查 Windows OpenSSH 和别名配置")
	}
	var status struct{ Error string }
	json.Unmarshal(outbuf.Bytes(), &status)
	if status.Error != "" {
		return errors.New("控制端返回异常，请检查控制端配置与运行状态")
	}
	if e = json.Unmarshal(outbuf.Bytes(), out); e != nil {
		return errors.New("控制端回复格式不正确，请核对 desktop_bridge.py")
	}
	return nil
}
func (a *App) syncRemote(ctx context.Context) error {
	if !a.syncer.TryLock() {
		return errors.New("正在刷新节点")
	}
	defer a.syncer.Unlock()
	alias := a.settings().Alias
	var nodes M
	var remote []Receipt
	if e := a.rpc(ctx, alias, M{"op": "nodes"}, &nodes); e != nil {
		return e
	}
	if e := a.rpc(ctx, alias, M{"op": "list"}, &remote); e != nil {
		return e
	}
	if nodes == nil {
		nodes = M{}
	}
	if remote == nil {
		remote = []Receipt{}
	}
	a.guard.Lock()
	defer a.guard.Unlock()
	if a.settings().Alias != alias {
		return errors.New("连接已切换，请重新同步")
	}
	stamp := now()
	return a.db.Update(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("config"))
		for k, v := range map[string]any{"nodes": nodes, "remote": remote, "synced": stamp} {
			data, e := json.Marshal(v)
			if e != nil {
				return e
			}
			if e := b.Put([]byte(k), data); e != nil {
				return e
			}
		}
		return nil
	})
}
func (a *App) connectSSH(ctx context.Context, alias string) (M, error) {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return nil, errors.New("请先填写控制端的 SSH 别名或 user@host")
	}
	if !hostName.MatchString(alias) {
		return nil, errors.New("请填 SSH 别名或 user@host，不要附加命令参数")
	}
	if !a.syncer.TryLock() {
		return nil, errors.New("正在刷新节点")
	}
	defer a.syncer.Unlock()
	var nodes M
	var remote []Receipt
	if e := a.rpc(ctx, alias, M{"op": "nodes"}, &nodes); e != nil {
		return nil, e
	}
	if e := a.rpc(ctx, alias, M{"op": "list"}, &remote); e != nil {
		return nil, e
	}
	if nodes == nil {
		nodes = M{}
	}
	if remote == nil {
		remote = []Receipt{}
	}
	a.guard.Lock()
	defer a.guard.Unlock()
	old := a.settings()
	old.Alias = alias
	old.HasKey = false
	stamp := now()
	e := a.db.Update(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("config"))
		for k, v := range map[string]any{"settings": old, "nodes": nodes, "remote": remote, "synced": stamp} {
			data, e := json.Marshal(v)
			if e != nil {
				return e
			}
			if e := b.Put([]byte(k), data); e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	return M{"alias": alias, "synced": stamp}, nil
}
func (a *App) disconnectSSH() error {
	if !a.syncer.TryLock() {
		return errors.New("正在刷新节点")
	}
	defer a.syncer.Unlock()
	a.guard.Lock()
	defer a.guard.Unlock()
	old := a.settings()
	old.Alias = ""
	old.HasKey = false
	return a.db.Update(func(t *bolt.Tx) error {
		b := t.Bucket([]byte("config"))
		data, e := json.Marshal(old)
		if e != nil {
			return e
		}
		if e := b.Put([]byte("settings"), data); e != nil {
			return e
		}
		b.Delete([]byte("nodes"))
		b.Delete([]byte("remote"))
		b.Delete([]byte("synced"))
		return nil
	})
}

func (s Step) job() M {
	v := M{"node": s.Node, "action": s.Action, "project": s.Project, "timeout": s.Timeout}
	if s.Action != "health" {
		v["agent"] = s.Agent
	}
	if s.Action == "ask" {
		v["prompt"] = s.Prompt
		if s.Model != "" {
			v["model"] = s.Model
		}
		if s.Mode == "edit" {
			v["mode"] = "edit"
		}
	}
	if len(s.After) > 0 {
		v["after"] = s.After
	}
	if len(s.Include) > 0 {
		v["include"] = s.Include
	}
	return v
}

// A workflow's JSON key order is its topological order on the remote controller.
func plan(steps []Step) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, s := range steps {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(s.Name)
		j, _ := json.Marshal(s.job())
		b.Write(k)
		b.WriteByte(':')
		b.Write(j)
	}
	b.WriteByte('}')
	return b.Bytes()
}
func checkRun(r *Run) error {
	if len(r.Steps) < 1 || len(r.Steps) > 64 {
		return errors.New("流程需要 1 到 64 步")
	}
	if len([]rune(r.Title)) > 100 {
		return errors.New("标题过长")
	}
	done := map[string]bool{}
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.Project == "" {
			s.Project = "desk"
		}
		if s.Timeout == 0 {
			s.Timeout = 900
		}
		if s.Action == "" {
			s.Action = "ask"
		}
		if s.Name == "constructor" || s.Name == "prototype" || !nameRE.MatchString(s.Name) || !nameRE.MatchString(s.Node) || !nameRE.MatchString(s.Project) || done[s.Name] {
			return fmt.Errorf("第 %d 步名称重复或不规范", i+1)
		}
		for _, p := range append(append([]string{}, s.After...), s.Include...) {
			if !done[p] {
				return errors.New("依赖只能指向前面的步骤")
			}
		}
		if s.Timeout < 1 || s.Timeout > 14400 {
			return errors.New("超时范围 1 到 14400 秒")
		}
		if s.Action != "health" && s.Action != "ask" && s.Action != "version" {
			return errors.New("未知操作")
		}
		if s.Action != "health" && !isNative(s.Agent) && !(s.Node != "local" && adapterRE.MatchString(s.Agent) && s.Action == "ask" && s.Model == "" && s.Mode != "edit") {
			return errors.New("不支持此 Agent 或操作")
		}
		if s.Action != "ask" && len(s.Include) > 0 {
			return errors.New("仅提问步骤能传入结果")
		}
		if s.Action == "ask" {
			if strings.TrimSpace(s.Prompt) == "" || len([]rune(s.Prompt)) > 32768 || strings.HasPrefix(strings.TrimSpace(s.Prompt), "/") {
				return errors.New("任务指令为空、超长或以斜杠开头")
			}
			if s.Model != "" && !modelRE.MatchString(s.Model) {
				return errors.New("模型名格式不正确")
			}
			if s.Mode == "edit" && s.Project == "desk" {
				return errors.New("编辑仅允许在明确授权的项目中进行")
			}
		}
		if s.Mode != "" && s.Mode != "plan" && s.Mode != "edit" {
			return errors.New("未知执行模式")
		}
		done[s.Name] = true
	}
	return nil
}
type localExecLock struct {
	path  string
	write bool
}

func canonicalLockPath(cwd string) string {
	clean := filepath.Clean(cwd)
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(real)
	}
	return clean
}

func sameOrSubdirPath(target, base string) bool {
	if target == "" || base == "" {
		return false
	}
	t := filepath.Clean(target)
	b := filepath.Clean(base)
	if runtime.GOOS == "windows" {
		t = strings.ToLower(t)
		b = strings.ToLower(b)
	}
	if t == b {
		return true
	}
	if !strings.HasSuffix(b, string(os.PathSeparator)) {
		b += string(os.PathSeparator)
	}
	return strings.HasPrefix(t, b)
}

func pathsOverlap(p1, p2 string) bool {
	return sameOrSubdirPath(p1, p2) || sameOrSubdirPath(p2, p1)
}

func (a *App) acquireLocalLock(cwd string, write bool) (func(), bool) {
	path := canonicalLockPath(cwd)
	a.local.Lock()
	defer a.local.Unlock()
	if a.localActive == nil {
		a.localActive = map[uint64]localExecLock{}
	}
	for _, active := range a.localActive {
		if pathsOverlap(path, active.path) && (write || active.write) {
			return nil, false
		}
	}
	a.localSeq++
	lockID := a.localSeq
	a.localActive[lockID] = localExecLock{path: path, write: write}
	return func() {
		a.local.Lock()
		delete(a.localActive, lockID)
		a.local.Unlock()
	}, true
}

func (a *App) callLocal(ctx context.Context, s Step) (string, error) {
	return a.callLocalWithActivity(ctx, s, nil)
}

func (a *App) callLocalWithActivity(ctx context.Context, s Step, onActivity func(int)) (string, error) {
	if s.Action == "health" {
		b, _ := json.Marshal(localNode())
		return string(b), nil
	}
	bin := findCLI(s.Agent)
	if bin == "" {
		return "", errors.New("在本机没有找到 " + s.Agent)
	}
	cwd, e := a.directory(s)
	if e != nil {
		return "", e
	}
	release, ok := a.acquireLocalLock(cwd, s.Mode == "edit")
	if !ok {
		return "", errors.New("本机工作目录正忙，请稍后再试")
	}
	defer release()
	stepCtx, cancel := context.WithTimeout(ctx, time.Duration(s.Timeout)*time.Second)
	defer cancel()
	args := []string{"--version"}
	input := ""
	file := filepath.Join(a.dir, "answer-"+id()+".txt")
	if s.Action == "ask" {
		input = s.Prompt
		switch s.Agent {
		case "claude":
			args = []string{"-p", "--permission-mode", "plan", "--no-session-persistence", "--tools", "", "--output-format", "json"}
		case "agy":
			args = []string{"--mode", "plan", "--sandbox", "--disable-slash-commands", "--input-format", "stream-json", "--output-format", "stream-json"}
			data, _ := json.Marshal(M{"event": "user", "message": M{"content": s.Prompt}})
			input = string(data) + "\n"
		case "codex":
			args = []string{"exec", "--sandbox", "read-only", "--skip-git-repo-check", "--output-last-message", file}
			defer os.Remove(file)
		case "opencode":
			args = []string{"run", "--agent", "plan", "--format", "json"}
		default:
			return "", errors.New("Agent 不支持")
		}
		if s.Mode == "edit" {
			switch s.Agent {
			case "codex":
				args[2] = "workspace-write"
			case "agy":
				args[1] = "accept-edits"
			case "claude":
				args = []string{"-p", "--permission-mode", "acceptEdits", "--no-session-persistence", "--output-format", "json"}
			case "opencode":
				args[2] = "build"
			}
		} else if s.Agent == "claude" && s.Project != "" {
			args[5] = "Read,Grep,Glob"
		}
		if s.Model != "" {
			if !modelRE.MatchString(s.Model) {
				return "", errors.New("模型名称不正确")
			}
			args = append(args, "--model", s.Model)
		}
		if s.Agent == "codex" {
			args = append(args, "-")
		}
	}
	cmd, e := nativeCmd(bin, args)
	if e != nil {
		return "", e
	}
	cmd.Dir = cwd
	cmd.Stdin = strings.NewReader(input)
	quiet(cmd)
	cmd.WaitDelay = 2 * time.Second
	out := &limited{max: 4 << 20}
	if onActivity != nil {
		cmd.Stdout = &activityWriter{dst: out, onWrite: onActivity}
		cmd.Stderr = &activityWriter{dst: io.Discard, onWrite: onActivity}
	} else {
		cmd.Stdout = out
	}
	if e := runManagedCmd(stepCtx, cmd); e != nil {
		var scopeErr *processScopeError
		if errors.As(e, &scopeErr) {
			return "", e
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if stepCtx.Err() != nil {
			return "", stepCtx.Err()
		}
		return "", errors.New(s.Agent + " 运行失败，请检查版本、登录状态及模型设置")
	}
	text := strings.TrimSpace(out.String())
	if s.Action == "ask" {
		switch s.Agent {
		case "codex":
			b, e := os.ReadFile(file)
			if e != nil {
				return "", errors.New("未收到 Codex 回答")
			}
			text = string(b)
		case "claude":
			var v struct {
				Result string
				Bad    bool `json:"is_error"`
			}
			if json.Unmarshal(out.Bytes(), &v) != nil || v.Bad {
				return "", errors.New("Claude 未正常完成")
			}
			text = v.Result
		default:
			var b strings.Builder
			for _, line := range strings.Split(text, "\n") {
				var v struct {
					Type, Event string
					Part        struct{ Text string }
					Result      struct {
						Response string
						Bad      bool `json:"is_error"`
					}
				}
				if json.Unmarshal([]byte(line), &v) != nil {
					continue
				}
				if v.Type == "error" || v.Result.Bad {
					return "", errors.New("Agent 返回异常")
				}
				if v.Event == "result" {
					b.WriteString(v.Result.Response)
				}
				if v.Type == "text" {
					b.WriteString(v.Part.Text)
				}
			}
			text = b.String()
		}
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("Agent 未返回可用内容")
	}
	return cut(text, 32768), nil
}
