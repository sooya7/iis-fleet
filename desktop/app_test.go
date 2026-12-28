package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func testApp(t *testing.T) *App {
	t.Helper()
	a, e := openApp(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(a.close)
	return a
}
func TestAuth(t *testing.T) {
	a := testApp(t)
	a.host = "127.0.0.1:5656"
	h := a.handler()
	for _, row := range []struct {
		token, host, origin string
		want                int
	}{
		{"", a.host, "", 403}, {a.token, "bad.test", "", 403}, {a.token, a.host, "https://example.org", 403}, {a.token, a.host, "http://" + a.host, 200}} {
		r := httptest.NewRequest("POST", "http://"+row.host+"/api/state", strings.NewReader("{}"))
		r.Header.Set("Origin", row.origin)
		r.Header.Set("X-Fleet", row.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != row.want || strings.Contains(w.Body.String(), a.token) {
			t.Fatalf("guard %d", w.Code)
		}
	}
}
func TestPrivacy(t *testing.T) {
	a := testApp(t)
	for _, s := range []string{"http://example.org", "https://user:pass@host/v1", "http://127.0.0.1:9/?api_key=x", "file:///tmp", "javascript:bad"} {
		if checkURL(s) == nil {
			t.Fatal(s)
		}
	}
	if checkURL("https://example.org/v1") != nil {
		t.Fatal("HTTPS rejected")
	}
	a.remember(Entry{Text: "最喜欢鲈鱼", Pinned: true})
	s := a.settings()
	if !strings.Contains(a.context(s, "吃什么")[0].Content, "鲈鱼") {
		t.Fatal("no recall")
	}
	s.Recall = false
	if strings.Contains(a.context(s, "吃什么")[0].Content, "鲈鱼") {
		t.Fatal("recall disabled")
	}
	for i := 0; i < 80; i++ {
		m, _ := a.entry("messages", "user", strings.Repeat("字", 1000))
		m.State = "done"
		a.save("messages", m.ID, m)
	}
	turns := a.context(s, "test")
	if len(turns) > s.Recent+2 {
		t.Fatal("too much context")
	}
}
func TestWorkspaces(t *testing.T) {
	a := testApp(t)
	dir := t.TempDir()
	s := Step{Node: "local", Project: "work", Mode: "edit"}
	p := Project{Name: "work", Path: dir}
	if a.project(p, false) != nil {
		t.Fatal("registration")
	}
	if _, e := a.directory(s); e == nil {
		t.Fatal("unapproved edit")
	}
	p.Edit = true
	a.project(p, false)
	if _, e := a.directory(s); e != nil {
		t.Fatal(e)
	}
	info := a.localInfo()
	ed, ok := info["editable"].(M)
	if !ok || ed["desk"] != false || ed["work"] != true {
		t.Fatalf("unexpected local editable map: %#v", info["editable"])
	}
	a.project(p, true)
	if _, e := a.directory(s); e == nil {
		t.Fatal("revocation")
	}
	if _, e := os.Stat(dir); e != nil {
		t.Fatal("removed content")
	}
}
func TestPlanOrder(t *testing.T) {
	steps := []Step{{Name: "z", Node: "beta", Action: "health"}, {Name: "a", Node: "alpha", Action: "ask", Agent: "agy", Prompt: "do not change me", Include: []string{"z"}}}
	r := Run{Steps: steps}
	if e := checkRun(&r); e != nil {
		t.Fatal(e)
	}
	data, _ := json.Marshal(M{"plan": plan(steps)})
	if bytes.Index(data, []byte(`"z":`)) > bytes.Index(data, []byte(`"a":`)) {
		t.Fatal("dependency order lost")
	}
	r.Steps[0].After = []string{"a"}
	if checkRun(&r) == nil {
		t.Fatal("accepted cycle")
	}
	if status(map[string]Result{"a": {State: "uncertain"}, "b": {State: "queued"}}) != "uncertain" {
		t.Fatal("infinite wait")
	}
}
func TestConcurrentSubmit(t *testing.T) {
	a := testApp(t)
	key := id()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := a.start(Run{ID: key, Steps: []Step{{Name: "s", Node: "local", Action: "health"}}})
			if e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	a.wg.Wait()
	if len(entries[Run](a, "runs")) != 1 || len(entries[Entry](a, "messages")) != 1 {
		t.Fatal("duplicated")
	}
	_, e := a.start(Run{ID: key, Steps: []Step{{Name: "other", Node: "local", Action: "health"}}})
	if e == nil {
		t.Fatal("conflicting submission allowed")
	}
}
func TestChatNoModel(t *testing.T) {
	a := testApp(t)
	rec := httptest.NewRecorder()
	a.chatHTTP(rec, httptest.NewRequest("POST", "/", nil), "记住：每周五汇报")
	if !strings.Contains(rec.Body.String(), "每周五汇报") {
		t.Fatal(rec.Body.String())
	}
	if len(entries[Entry](a, "memory")) != 1 {
		t.Fatal()
	}
}
func TestInterruptedStream(t *testing.T) {
	a := testApp(t)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n"))
	}))
	defer stub.Close()
	s := a.settings()
	s.Chat = "api"
	s.Model = "sim"
	s.Base = stub.URL
	if e := a.configure(s, "", false); e != nil {
		t.Fatal(e)
	}
	a.chatHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), "你好")
	rows := entries[Entry](a, "messages")
	if rows[1].Text != "part" || rows[1].State != "interrupted" {
		t.Fatal("partial lost")
	}
}
func TestCancel(t *testing.T) {
	a := testApp(t)
	started := make(chan struct{})
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer stub.Close()
	s := a.settings()
	s.Chat = "api"
	s.Model = "sim"
	s.Base = stub.URL
	a.configure(s, "", false)
	done := make(chan struct{})
	go func() {
		a.chatHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), "请等")
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("start")
	}
	rec := httptest.NewRecorder()
	a.chatHTTP(rec, httptest.NewRequest("POST", "/", nil), "second")
	if rec.Code != 400 {
		t.Fatal("accepted concurrent chat")
	}
	a.api(context.Background(), "stop", input{})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("did not cancel")
	}
}
func TestRemoteRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux fake SSH")
	}
	a := testApp(t)
	root := t.TempDir()
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_LOG", filepath.Join(root, "trace"))
	fake := `#!/usr/bin/env python3
import json,sys,os
req=json.load(sys.stdin)
assert sys.argv[-2]=='holder' and sys.argv[-1]=='cd /opt/iis-fleet && python3 desktop_bridge.py'
with open(os.environ['FAKE_LOG'],'a') as f:print(req['op'],file=f)
if req['op']=='submit':sys.exit(1)
print(json.dumps(dict(run='a'*32,steps={'s':dict(state='success',output='received')})))
`
	os.WriteFile(filepath.Join(root, "ssh"), []byte(fake), 0700)
	s := a.settings()
	s.Alias = "holder"
	a.configure(s, "", false)
	key, e := a.start(Run{ID: id(), Steps: []Step{{Name: "s", Node: "remote", Action: "health"}}})
	if e != nil {
		t.Fatal(e)
	}
	a.wg.Wait()
	var r Run
	a.load("runs", key, &r)
	b, _ := os.ReadFile(filepath.Join(root, "trace"))
	if string(b) != "submit\nlookup\nshow\n" || r.State != "success" {
		t.Fatal(string(b), r.Error)
	}
}
func TestLocalFormats(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake command executables")
	}
	a := testApp(t)
	root := t.TempDir()
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	fake := `#!/usr/bin/env python3
import sys,json,pathlib
a=pathlib.Path(sys.argv[0]).name
p=sys.stdin.read()
if a=='agy':p=json.loads(p)['message']['content']
assert p=='请求 $() %PATH% 中文'
if a=='claude':print(json.dumps(dict(result='ok')))
if a=='codex':pathlib.Path(sys.argv[sys.argv.index('--output-last-message')+1]).write_text('ok')
if a=='agy':print(json.dumps(dict(event='result',result=dict(response='ok'))))
if a=='opencode':print(json.dumps(dict(type='text',part=dict(text='ok'))))
`
	for _, ag := range native {
		os.WriteFile(filepath.Join(root, ag), []byte(fake), 0700)
		got, e := a.callLocal(context.Background(), Step{Action: "ask", Project: "desk", Agent: ag, Prompt: "请求 $() %PATH% 中文", Timeout: 3})
		if e != nil || got != "ok" {
			t.Fatal(ag, got, e)
		}
	}
}

func TestLoopStops(t *testing.T) {
	a := testApp(t)
	r := Run{Title: "test", ID: id(), Steps: []Step{{Name: "s", Node: "local", Action: "health"}}}
	if _, e := a.queueLoop(r, 5, 1, true); e == nil {
		t.Fatal("cannot pass data into health")
	}
	if _, e := a.queueLoop(r, 33, 1, false); e == nil {
		t.Fatal("unbounded loop")
	}
	if _, e := a.queueLoop(r, 2, 1, false); e != nil {
		t.Fatal(e)
	}
	if _, e := a.queueLoop(r, 2, 1, false); e != nil {
		t.Fatal(e)
	}
	var l Loop
	for i := 0; i < 80; i++ {
		a.load("loops", r.ID, &l)
		if l.Done == 1 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if l.Done != 1 || l.State != "queued" {
		t.Fatal("loop never reached interval", l)
	}
	a.endLoop(r.ID)
	a.wg.Wait()
	a.load("loops", r.ID, &l)
	if l.State != "cancelled" || len(entries[Run](a, "runs")) != 1 {
		t.Fatal(l)
	}
}
