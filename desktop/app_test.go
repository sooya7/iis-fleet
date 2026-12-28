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

func withFakeProtect(t *testing.T) {
	t.Helper()
	orig := protectData
	protectData = func(data []byte, save bool) ([]byte, error) {
		if save {
			return append([]byte("enc:"), data...), nil
		}
		if !bytes.HasPrefix(data, []byte("enc:")) {
			return nil, os.ErrInvalid
		}
		return append([]byte{}, data[4:]...), nil
	}
	t.Cleanup(func() { protectData = orig })
}

func TestDecoupledAPISettingsAndKeyLifecycle(t *testing.T) {
	withFakeProtect(t)
	dir := t.TempDir()
	a, e := openApp(dir)
	if e != nil {
		t.Fatal(e)
	}

	// 1. Configure API while SSH is unset.
	if e := a.configureAPI(Settings{Chat: "api", LocalAgent: "claude", Base: "https://api.example.test/v1/", Model: "m1"}, "sk-placeholder-12345"); e != nil {
		t.Fatalf("configureAPI failed: %v", e)
	}
	s := a.settings()
	if s.Chat != "api" || s.Base != "https://api.example.test/v1" || s.Model != "m1" || !s.HasKey || s.Alias != "" {
		t.Fatalf("unexpected settings after API save: %+v", s)
	}

	// 2. Update API Model with blank key -> preserves existing secret.
	if e := a.configureAPI(Settings{Chat: "api", LocalAgent: "claude", Base: "https://api.example.test/v1", Model: "m2"}, ""); e != nil {
		t.Fatalf("configureAPI blank key update failed: %v", e)
	}
	s = a.settings()
	if s.Model != "m2" || !s.HasKey {
		t.Fatalf("blank key overwrote secret or failed to update model: %+v", s)
	}

	// 3. Changing Base with blank key while HasKey is true must fail and keep previous values.
	if e := a.configureAPI(Settings{Chat: "api", LocalAgent: "claude", Base: "https://other.example.test/v1", Model: "m3"}, ""); e == nil {
		t.Fatal("expected error when changing Base with blank key while key exists")
	}
	s = a.settings()
	if s.Base != "https://api.example.test/v1" || s.Model != "m2" || !s.HasKey {
		t.Fatalf("failed Base change mutated settings: %+v", s)
	}

	// 4. Independent general save does not overwrite API or secret.
	if e := a.configureGeneral(Settings{Persona: "新的偏好", Recent: 20, Theme: "dark", Recall: false, ShareStatus: true, Tray: true}); e != nil {
		t.Fatalf("configureGeneral failed: %v", e)
	}
	s = a.settings()
	if s.Theme != "dark" || s.Recent != 20 || s.Base != "https://api.example.test/v1" || s.Model != "m2" || !s.HasKey {
		t.Fatalf("configureGeneral clobbered API settings: %+v", s)
	}

	// 5. Persist across restart.
	a.close()
	a, e = openApp(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	s = a.settings()
	if s.Theme != "dark" || s.Base != "https://api.example.test/v1" || s.Model != "m2" || !s.HasKey {
		t.Fatalf("settings lost after restart: %+v", s)
	}

	// 6. Explicit clearKey removes only secret, preserving Base/Model/Theme.
	if e := a.clearKey(); e != nil {
		t.Fatalf("clearKey failed: %v", e)
	}
	s = a.settings()
	if s.HasKey || s.Base != "https://api.example.test/v1" || s.Model != "m2" || s.Theme != "dark" {
		t.Fatalf("clearKey affected non-secret settings: %+v", s)
	}

	// 7. After explicit clearKey, changing Base with blank key succeeds.
	if e := a.configureAPI(Settings{Chat: "api", LocalAgent: "claude", Base: "https://other.example.test/v1", Model: "m3"}, ""); e != nil {
		t.Fatalf("configureAPI after clearKey failed: %v", e)
	}
	s = a.settings()
	if s.Base != "https://other.example.test/v1" || s.Model != "m3" || s.HasKey {
		t.Fatalf("unexpected settings after Base change: %+v", s)
	}
}

func TestModelsUsesCandidateWithoutSavingOrLeaking(t *testing.T) {
	withFakeProtect(t)
	a := testApp(t)

	gw1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-saved-secret" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"RAW_GW1_LEAK Bearer sk-saved-secret"}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"saved-model"}]}`))
	}))
	defer gw1.Close()

	var gw2LastAuth string
	gw2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gw2LastAuth = r.Header.Get("Authorization")
		if gw2LastAuth != "Bearer sk-candidate-secret" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"RAW_UPSTREAM_LEAK Authorization: Bearer sk-candidate-secret BEGIN PRIVATE KEY"}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"cand-b"},{"id":"cand-a"}]}`))
	}))
	defer gw2.Close()

	// Seed saved settings on gw1 with Chat="guide" and Alias="saved-host".
	if e := a.configure(Settings{
		Alias: "saved-host", Base: gw1.URL, Model: "saved-model", Chat: "guide",
		LocalAgent: "claude", Recent: 16, Theme: "light",
	}, "sk-saved-secret", false); e != nil {
		t.Fatal(e)
	}

	// Fetch models from candidate gw2 with candidate key -> succeeds without saving or mutating Chat/Alias/Base.
	got, e := a.models(context.Background(), gw2.URL, "sk-candidate-secret")
	if e != nil {
		t.Fatalf("candidate models failed: %v", e)
	}
	if len(got) != 2 || got[0] != "cand-a" || got[1] != "cand-b" {
		t.Fatalf("unexpected candidate models: %v", got)
	}
	s := a.settings()
	if s.Base != gw1.URL || s.Model != "saved-model" || s.Chat != "guide" || s.Alias != "saved-host" || !s.HasKey {
		t.Fatalf("models() unexpectedly modified saved settings: %+v", s)
	}

	// Fetch models from DIFFERENT candidate gw2 with blank key -> must NOT send saved gw1 key, and must sanitize error.
	gw2LastAuth = ""
	_, e = a.models(context.Background(), gw2.URL, "")
	if e == nil {
		t.Fatal("expected 401 error from gw2 without candidate key")
	}
	if gw2LastAuth != "" {
		t.Fatalf("saved key leaked to different host: %q", gw2LastAuth)
	}
	for _, forbidden := range []string{"RAW_UPSTREAM_LEAK", "sk-saved-secret", "sk-candidate-secret", "Bearer", "PRIVATE KEY"} {
		if strings.Contains(e.Error(), forbidden) {
			t.Fatalf("error leaked sensitive/raw upstream content %q: %s", forbidden, e.Error())
		}
	}

	// Fetch models from SAME base gw1 with blank key -> reuses saved key.
	got, e = a.models(context.Background(), gw1.URL+"/", "")
	if e != nil || len(got) != 1 || got[0] != "saved-model" {
		t.Fatalf("expected saved key reuse for same base, got %v, %v", got, e)
	}

	// Non-loopback HTTP remains blocked.
	if _, e := a.models(context.Background(), "http://192.168.1.5/v1", ""); e == nil {
		t.Fatal("expected non-loopback HTTP to remain rejected")
	}
}

func TestDecoupledSSHConnectAtomicAndFailurePreservesCache(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux fake SSH")
	}
	dir := t.TempDir()
	a, e := openApp(dir)
	if e != nil {
		t.Fatal(e)
	}

	root := t.TempDir()
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	traceFile := filepath.Join(root, "ssh_trace")
	t.Setenv("FAKE_SSH_TRACE", traceFile)
	fakeSSH := `#!/usr/bin/env python3
import json, os, sys
req = json.load(sys.stdin)
alias = sys.argv[-2]
with open(os.environ["FAKE_SSH_TRACE"], "a") as f:
    f.write(alias + ":" + req["op"] + "\n")
if alias == "host-fail-stderr":
    sys.stderr.write("Permission denied (publickey) -----BEGIN OPENSSH PRIVATE KEY----- secret-key-material\n")
    sys.exit(255)
if alias == "host-fail-bridge":
    print(json.dumps({"error": "RAW_BRIDGE_LEAK_TOKEN_XYZ"}))
    sys.exit(0)
if alias == "host-a":
    if req["op"] == "nodes":
        print(json.dumps({"alpha": {"freeMiB": 20480, "load1": 0.2, "agents": ["claude"], "projects": ["desk"]}}))
    elif req["op"] == "list":
        print(json.dumps([{"run": "a"*32, "steps": {"s1": {"state": "success", "output": "ok", "node": "alpha"}}}]))
    sys.exit(0)
if alias == "host-b":
    if req["op"] == "nodes":
        print(json.dumps({"beta": {"freeMiB": 40960, "load1": 0.5, "agents": ["codex"], "projects": ["desk"]}}))
    elif req["op"] == "list":
        print(json.dumps([]))
    sys.exit(0)
sys.exit(1)
`
	if e := os.WriteFile(filepath.Join(root, "ssh"), []byte(fakeSSH), 0700); e != nil {
		t.Fatal(e)
	}

	// 1. Connect SSH while API is completely unconfigured -> succeeds atomically.
	res, e := a.connectSSH(context.Background(), "host-a")
	if e != nil {
		t.Fatalf("connectSSH host-a failed: %v", e)
	}
	if res["alias"] != "host-a" {
		t.Fatalf("unexpected connectSSH result: %v", res)
	}
	var nodesA M
	var syncedA int64
	var remoteA []Receipt
	a.load("config", "nodes", &nodesA)
	a.load("config", "synced", &syncedA)
	a.load("config", "remote", &remoteA)
	if a.settings().Alias != "host-a" || nodesA["alpha"] == nil || syncedA == 0 || len(remoteA) != 1 {
		t.Fatalf("host-a state not atomically saved: alias=%q nodes=%v synced=%d remote=%d", a.settings().Alias, nodesA, syncedA, len(remoteA))
	}

	// 2. Failing SSH candidates (both stderr private key leak and bridge error leak) preserve previous alias and cache.
	for _, bad := range []string{"host-fail-stderr", "host-fail-bridge"} {
		_, e := a.connectSSH(context.Background(), bad)
		if e == nil {
			t.Fatalf("expected failure for %s", bad)
		}
		for _, forbidden := range []string{"OPENSSH PRIVATE KEY", "secret-key-material", "RAW_BRIDGE_LEAK_TOKEN_XYZ"} {
			if strings.Contains(e.Error(), forbidden) {
				t.Fatalf("SSH error leaked %q: %s", forbidden, e.Error())
			}
		}
		var nodesAfter M
		var syncedAfter int64
		var remoteAfter []Receipt
		a.load("config", "nodes", &nodesAfter)
		a.load("config", "synced", &syncedAfter)
		a.load("config", "remote", &remoteAfter)
		if a.settings().Alias != "host-a" || nodesAfter["alpha"] == nil || syncedAfter != syncedA || len(remoteAfter) != 1 {
			t.Fatalf("failed connectSSH(%s) clobbered previous SSH state: alias=%q nodes=%v synced=%d", bad, a.settings().Alias, nodesAfter, syncedAfter)
		}
	}

	// 3. Configure API independently -> must NOT wipe SSH alias or cache.
	if e := a.configureAPI(Settings{Chat: "api", LocalAgent: "claude", Base: "https://api.example.test/v1", Model: "m1"}, ""); e != nil {
		t.Fatalf("configureAPI failed: %v", e)
	}
	if a.settings().Alias != "host-a" {
		t.Fatalf("configureAPI overwrote SSH alias: %+v", a.settings())
	}

	// 4. Switch to host-b -> atomically updates alias + cache while preserving API settings.
	if _, e := a.connectSSH(context.Background(), "host-b"); e != nil {
		t.Fatalf("connectSSH host-b failed: %v", e)
	}
	// Restart App to verify persistence.
	a.close()
	a, e = openApp(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	var nodesB M
	a.load("config", "nodes", &nodesB)
	s := a.settings()
	if s.Alias != "host-b" || nodesB["beta"] == nil || nodesB["alpha"] != nil || s.Base != "https://api.example.test/v1" || s.Model != "m1" {
		t.Fatalf("host-b or API settings did not persist cleanly across restart: s=%+v nodes=%v", s, nodesB)
	}

	// 5. Explicit disconnectSSH clears SSH alias and cache while keeping API settings.
	if e := a.disconnectSSH(); e != nil {
		t.Fatalf("disconnectSSH failed: %v", e)
	}
	var nodesCleared M
	if a.load("config", "nodes", &nodesCleared) || a.settings().Alias != "" {
		t.Fatalf("disconnectSSH did not clear alias/cache: alias=%q nodes=%v", a.settings().Alias, nodesCleared)
	}
	if a.settings().Base != "https://api.example.test/v1" || a.settings().Model != "m1" {
		t.Fatalf("disconnectSSH clobbered API settings: %+v", a.settings())
	}
}

func TestRelinkProjectValidationAndPermissionReset(t *testing.T) {
	dir := t.TempDir()
	a, e := openApp(dir)
	if e != nil {
		t.Fatal(e)
	}

	parent := t.TempDir()
	oldDir := filepath.Join(parent, "old-work")
	newDir := filepath.Join(parent, "moved-work")
	newDir2 := filepath.Join(parent, "moved-work-2")
	for _, d := range []string{oldDir, newDir, newDir2} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	oldSentinel := filepath.Join(oldDir, "keep-old.txt")
	newSentinel := filepath.Join(newDir, "keep-new.txt")
	if err := os.WriteFile(oldSentinel, []byte("old-data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newSentinel, []byte("new-data"), 0600); err != nil {
		t.Fatal(err)
	}
	notADir := filepath.Join(parent, "plain-file.txt")
	if err := os.WriteFile(notADir, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}

	// Register existing project with Edit=true.
	if err := a.project(Project{Name: "work", Path: oldDir, Edit: true}, false); err != nil {
		t.Fatalf("initial project add failed: %v", err)
	}
	var saved Project
	if !a.load("projects", "work", &saved) || !saved.Edit {
		t.Fatalf("expected saved editable project, got %+v", saved)
	}
	oldCanonical := saved.Path

	// Normal project() still rejects silently changing path for an existing alias.
	if err := a.project(Project{Name: "work", Path: newDir, Edit: true}, false); err == nil {
		t.Fatal("project() must continue rejecting path changes for existing alias")
	}

	// Reject reserved desk workspace and nonexistent project alias.
	expectOld := RelinkExpect{OldPath: oldCanonical, OldEdit: true, Revision: saved.Revision}
	if err := a.relinkProject(Project{Name: "desk", Path: newDir, Edit: false}, expectOld); err == nil {
		t.Fatal("expected relinkProject to reject reserved desk")
	}
	if err := a.relinkProject(Project{Name: "missing", Path: newDir, Edit: false}, expectOld); err == nil {
		t.Fatal("expected relinkProject to reject nonexistent project")
	}

	// Same directory validation rules as a new project.
	home, _ := os.UserHomeDir()
	rootDir := filepath.VolumeName(newDir) + string(os.PathSeparator)
	invalidPaths := []string{
		"",
		"relative/path",
		filepath.Join(parent, "does-not-exist"),
		notADir,
		rootDir,
		home,
		a.dir,
		filepath.Join(a.dir, "desk"),
	}
	if err := os.MkdirAll(filepath.Join(a.dir, "desk"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range invalidPaths {
		if bad == "" && false {
			continue
		}
		if _, err := a.previewRelink(Project{Name: "work", Path: bad}); err == nil {
			t.Fatalf("previewRelink accepted invalid path %q", bad)
		}
		if err := a.relinkProject(Project{Name: "work", Path: bad}, expectOld); err == nil {
			t.Fatalf("relinkProject accepted invalid path %q", bad)
		}
	}
	// Failed validations must not mutate stored project.
	a.load("projects", "work", &saved)
	if saved.Path != oldCanonical || !saved.Edit {
		t.Fatalf("invalid relink mutated project: %+v", saved)
	}

	// Preview returns canonical path without mutating project.
	preview, err := a.previewRelink(Project{Name: "work", Path: filepath.Join(newDir, ".", "..", "moved-work"), Edit: false})
	if err != nil {
		t.Fatalf("previewRelink failed: %v", err)
	}
	newCanonical, _ := filepath.EvalSymlinks(newDir)
	if preview.Name != "work" || preview.OldPath != oldCanonical || preview.NewPath != newCanonical || !preview.OldEdit || preview.NewEdit || preview.Revision != saved.Revision {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	a.load("projects", "work", &saved)
	if saved.Path != oldCanonical || !saved.Edit {
		t.Fatalf("previewRelink mutated project: %+v", saved)
	}

	// Relink to moved directory defaulting Edit=false (must NOT transfer write permission).
	if err := a.relinkProject(Project{Name: "work", Path: newDir}, RelinkExpect{OldPath: preview.OldPath, OldEdit: preview.OldEdit, Revision: preview.Revision}); err != nil {
		t.Fatalf("relinkProject failed: %v", err)
	}
	a.load("projects", "work", &saved)
	if saved.Name != "work" || saved.Path != newCanonical || saved.Edit {
		t.Fatalf("unexpected project after read-only relink: %+v", saved)
	}
	if got, err := a.directory(Step{Node: "local", Project: "work", Mode: "plan"}); err != nil || got != newCanonical {
		t.Fatalf("expected plan directory %q, got %q err=%v", newCanonical, got, err)
	}
	if _, err := a.directory(Step{Node: "local", Project: "work", Mode: "edit"}); err == nil {
		t.Fatal("edit mode must be rejected after read-only relink")
	}

	// Neither folder was modified, deleted, copied, or renamed.
	if b, err := os.ReadFile(oldSentinel); err != nil || string(b) != "old-data" {
		t.Fatalf("old folder touched: %q %v", string(b), err)
	}
	if b, err := os.ReadFile(newSentinel); err != nil || string(b) != "new-data" {
		t.Fatalf("new folder touched: %q %v", string(b), err)
	}
	if _, err := os.Stat(filepath.Join(newDir, "keep-old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old folder content unexpectedly copied to new folder")
	}

	// Explicit Edit=true on relink grants edit access to the new folder.
	preview2, err := a.previewRelink(Project{Name: "work", Path: newDir2, Edit: true})
	if err != nil {
		t.Fatalf("previewRelink for explicit edit failed: %v", err)
	}
	if err := a.relinkProject(Project{Name: "work", Path: newDir2, Edit: true}, RelinkExpect{OldPath: preview2.OldPath, OldEdit: preview2.OldEdit, Revision: preview2.Revision}); err != nil {
		t.Fatalf("explicit edit relink failed: %v", err)
	}
	newCanonical2, _ := filepath.EvalSymlinks(newDir2)
	if got, err := a.directory(Step{Node: "local", Project: "work", Mode: "edit"}); err != nil || got != newCanonical2 {
		t.Fatalf("expected edit directory %q, got %q err=%v", newCanonical2, got, err)
	}

	// Persist across restart; reserved desk remains read-only.
	a.close()
	a, e = openApp(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	a.load("projects", "work", &saved)
	if saved.Name != "work" || saved.Path != newCanonical2 || !saved.Edit {
		t.Fatalf("relinked project did not persist across restart: %+v", saved)
	}
	if _, err := a.directory(Step{Node: "local", Project: "desk", Mode: "edit"}); err == nil {
		t.Fatal("reserved desk must remain read-only")
	}
}

func TestRelinkProjectActiveWorkBlockingAndRace(t *testing.T) {
	a := testApp(t)
	oldDir := t.TempDir()
	newDir := t.TempDir()
	otherDir := t.TempDir()
	if err := a.project(Project{Name: "work", Path: oldDir, Edit: true}, false); err != nil {
		t.Fatal(err)
	}
	if err := a.project(Project{Name: "other", Path: otherDir, Edit: false}, false); err != nil {
		t.Fatal(err)
	}
	var before, otherBefore Project
	a.load("projects", "work", &before)
	a.load("projects", "other", &otherBefore)
	expectWork := RelinkExpect{OldPath: before.Path, OldEdit: before.Edit, Revision: before.Revision}
	expectOther := RelinkExpect{OldPath: otherBefore.Path, OldEdit: otherBefore.Edit, Revision: otherBefore.Revision}

	// 1. Active worker referencing "work" blocks previewRelink and relinkProject.
	runID := id()
	if err := a.save("runs", runID, Run{
		ID:    runID,
		Title: "active-work",
		State: "running",
		Steps: []Step{{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Project: "work", Mode: "edit", Prompt: "check"}},
	}); err != nil {
		t.Fatal(err)
	}
	a.guard.Lock()
	a.workers[runID] = func() {}
	a.guard.Unlock()
	if _, err := a.previewRelink(Project{Name: "work", Path: newDir}); err == nil {
		t.Fatal("expected previewRelink to reject while active worker uses project")
	}
	if err := a.relinkProject(Project{Name: "work", Path: newDir}, expectWork); err == nil {
		t.Fatal("expected relinkProject to reject while active worker uses project")
	}
	var after Project
	a.load("projects", "work", &after)
	if after != before {
		t.Fatalf("blocked relink mutated project: %+v vs %+v", after, before)
	}

	// Active worker on "work" does NOT block relinking unrelated project "other".
	otherNew := t.TempDir()
	if err := a.relinkProject(Project{Name: "other", Path: otherNew}, expectOther); err != nil {
		t.Fatalf("unrelated active worker should not block relinking other project: %v", err)
	}
	a.guard.Lock()
	delete(a.workers, runID)
	a.guard.Unlock()

	// 2. Queued loop referencing "work" blocks relink even when a.workers is empty (between rounds).
	loopRun := Run{
		ID:    id(),
		Title: "queued-work-loop",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health", Project: "work"}},
	}
	if _, err := a.queueLoop(loopRun, 2, 1, false); err != nil {
		t.Fatal(err)
	}
	var l Loop
	for i := 0; i < 80; i++ {
		a.load("loops", loopRun.ID, &l)
		if l.Done == 1 && l.State == "queued" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if l.Done != 1 || l.State != "queued" {
		t.Fatalf("loop did not reach queued state: %+v", l)
	}
	if err := a.relinkProject(Project{Name: "work", Path: newDir}, expectWork); err == nil {
		t.Fatal("expected relinkProject to reject while queued loop references project")
	}
	a.load("projects", "work", &after)
	if after != before {
		t.Fatalf("queued-loop blocked relink mutated project: %+v vs %+v", after, before)
	}
	if err := a.endLoop(loopRun.ID); err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()

	// 3. Concurrent race between start() (edit mode on work) and relinkProject(work -> newDir, Edit=false).
	if runtime.GOOS == "linux" {
		binRoot := t.TempDir()
		t.Setenv("PATH", binRoot+":"+os.Getenv("PATH"))
		fakeClaude := "#!/bin/sh\necho '{\"result\":\"ok\"}'\n"
		if err := os.WriteFile(filepath.Join(binRoot, "claude"), []byte(fakeClaude), 0700); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var startErr, relinkErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, startErr = a.start(Run{
				ID:    id(),
				Title: "race-edit",
				Steps: []Step{{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Project: "work", Mode: "edit", Prompt: "check", Timeout: 5}},
			})
		}()
		go func() {
			defer wg.Done()
			relinkErr = a.relinkProject(Project{Name: "work", Path: newDir, Edit: false}, expectWork)
		}()
		wg.Wait()
		a.wg.Wait()
		if startErr == nil && relinkErr == nil {
			// Both can succeed ONLY if start completed completely before relink ran.
			// Wait: if relink ran first, start MUST have failed with unapproved edit.
			// Either way, final state must be consistent and race detector must be clean.
		}
		if relinkErr != nil {
			// If start won the lock first, relink was blocked while worker was active; retrying now must succeed.
			if err := a.relinkProject(Project{Name: "work", Path: newDir, Edit: false}, expectWork); err != nil {
				t.Fatalf("relink after worker completion failed: %v", err)
			}
		}
		newCanonical, _ := filepath.EvalSymlinks(newDir)
		a.load("projects", "work", &after)
		if after.Path != newCanonical || after.Edit {
			t.Fatalf("unexpected final project state after race: %+v", after)
		}
	}
}

func TestLoopUnaffectedByUnrelatedProjectRelink(t *testing.T) {
	a := testApp(t)
	a.loopUnit = 250 * time.Millisecond
	a.loopPoll = 20 * time.Millisecond

	dirA := t.TempDir()
	dirB := t.TempDir()
	dirBNew := t.TempDir()
	if err := a.project(Project{Name: "proj-a", Path: dirA, Edit: false}, false); err != nil {
		t.Fatal(err)
	}
	if err := a.project(Project{Name: "proj-b", Path: dirB, Edit: true}, false); err != nil {
		t.Fatal(err)
	}

	// 1. Two-round local health loop for proj-a completes both rounds when unrelated proj-b is relinked in between.
	loopA := Run{
		ID:    id(),
		Title: "health-proj-a",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health", Project: "proj-a"}},
	}
	if _, err := a.queueLoop(loopA, 2, 1, false); err != nil {
		t.Fatal(err)
	}
	var l Loop
	for i := 0; i < 80; i++ {
		a.load("loops", loopA.ID, &l)
		if l.Done == 1 && l.State == "queued" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if l.Done != 1 || l.State != "queued" {
		t.Fatalf("loopA did not reach queued after round 1: %+v", l)
	}

	// Active project proj-a is still denied while loopA is queued.
	if _, err := a.previewRelink(Project{Name: "proj-a", Path: dirBNew}); err == nil {
		t.Fatal("expected active project proj-a relink to remain denied")
	}

	// Unrelated project proj-b can be previewed and relinked between round 1 and round 2.
	prevB, err := a.previewRelink(Project{Name: "proj-b", Path: dirBNew, Edit: false})
	if err != nil {
		t.Fatalf("previewRelink on unrelated proj-b failed: %v", err)
	}
	if err := a.relinkProject(Project{Name: "proj-b", Path: prevB.NewPath, Edit: prevB.NewEdit}, RelinkExpect{
		OldPath: prevB.OldPath, OldEdit: prevB.OldEdit, Revision: prevB.Revision,
	}); err != nil {
		t.Fatalf("relinkProject on unrelated proj-b failed: %v", err)
	}

	// loopA must complete round 2 with state "success" (not "blocked").
	for i := 0; i < 120; i++ {
		a.load("loops", loopA.ID, &l)
		if l.State != "queued" && l.State != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if l.State != "success" || l.Done != 2 {
		t.Fatalf("expected loopA to complete both rounds cleanly, got %+v", l)
	}

	// 2. Changes to a referenced project between rounds MUST still be caught and block the loop.
	loopRef := Run{
		ID:    id(),
		Title: "health-proj-a-changed",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health", Project: "proj-a"}},
	}
	if _, err := a.queueLoop(loopRef, 2, 1, false); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 80; i++ {
		a.load("loops", loopRef.ID, &l)
		if l.Done == 1 && l.State == "queued" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if l.Done != 1 || l.State != "queued" {
		t.Fatalf("loopRef did not reach queued after round 1: %+v", l)
	}
	// Mutate referenced proj-a directly in DB to simulate config change.
	var projA Project
	a.load("projects", "proj-a", &projA)
	projA.Edit = true
	projA.Revision++
	if err := a.save("projects", "proj-a", projA); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 120; i++ {
		a.load("loops", loopRef.ID, &l)
		if l.State != "queued" && l.State != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if l.State != "blocked" || !strings.Contains(l.Reason, "配置已变更") {
		t.Fatalf("expected referenced project change to block loop, got %+v", l)
	}

	// 3. Remote node setting (Alias) changes are detected for remote plans, while ignored for local-only plans.
	localSteps := []Step{{Name: "s1", Node: "local", Action: "health", Project: "proj-a"}}
	remoteSteps := []Step{{Name: "s1", Node: "alpha", Action: "health"}}
	s := a.settings()
	s.Alias = "ctrl-1"
	if err := a.save("config", "settings", s); err != nil {
		t.Fatal(err)
	}
	localBefore := string(a.loopSnapshot(localSteps))
	remoteBefore := string(a.loopSnapshot(remoteSteps))
	s.Alias = "ctrl-2"
	if err := a.save("config", "settings", s); err != nil {
		t.Fatal(err)
	}
	if string(a.loopSnapshot(localSteps)) != localBefore {
		t.Fatal("local-only loop snapshot should not change when remote SSH alias changes")
	}
	if string(a.loopSnapshot(remoteSteps)) == remoteBefore {
		t.Fatal("remote loop snapshot must detect remote SSH alias change")
	}
}

func TestRelinkProjectStalePreviewRejected(t *testing.T) {
	a := testApp(t)
	oldDir := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	dirD := t.TempDir()
	dirE := t.TempDir()

	if err := a.project(Project{Name: "work", Path: oldDir, Edit: true}, false); err != nil {
		t.Fatal(err)
	}
	canonicalC, _ := filepath.EvalSymlinks(dirC)

	// Two windows both preview from the same initial state (old -> B and old -> C).
	prev1, err := a.previewRelink(Project{Name: "work", Path: dirB, Edit: false})
	if err != nil {
		t.Fatalf("window 1 preview failed: %v", err)
	}
	prev2, err := a.previewRelink(Project{Name: "work", Path: dirC, Edit: false})
	if err != nil {
		t.Fatalf("window 2 preview failed: %v", err)
	}

	// Window 2 confirms old -> C first: succeeds.
	if err := a.relinkProject(
		Project{Name: prev2.Name, Path: prev2.NewPath, Edit: prev2.NewEdit},
		RelinkExpect{OldPath: prev2.OldPath, OldEdit: prev2.OldEdit, Revision: prev2.Revision},
	); err != nil {
		t.Fatalf("window 2 relink failed: %v", err)
	}

	// Window 1 confirms stale old -> B: must be rejected without overwriting C and ask for a fresh preview.
	err = a.relinkProject(
		Project{Name: prev1.Name, Path: prev1.NewPath, Edit: prev1.NewEdit},
		RelinkExpect{OldPath: prev1.OldPath, OldEdit: prev1.OldEdit, Revision: prev1.Revision},
	)
	if err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatalf("expected stale preview rejection asking for fresh preview, got: %v", err)
	}
	var saved Project
	a.load("projects", "work", &saved)
	if saved.Path != canonicalC || saved.Edit {
		t.Fatalf("stale confirmation overwrote C: %+v", saved)
	}

	// Missing Expected precondition via API is also rejected without overwriting C.
	if _, err := a.api(context.Background(), "relinkProject", input{
		Project: Project{Name: "work", Path: dirB, Edit: false},
	}); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatalf("expected missing Expected to be rejected, got: %v", err)
	}
	a.load("projects", "work", &saved)
	if saved.Path != canonicalC {
		t.Fatalf("missing Expected overwrote C: %+v", saved)
	}

	// Edit permission toggle via project() also invalidates an earlier preview.
	prevBeforeEdit, err := a.previewRelink(Project{Name: "work", Path: dirD, Edit: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.project(Project{Name: "work", Path: canonicalC, Edit: true}, false); err != nil {
		t.Fatal(err)
	}
	if err := a.relinkProject(
		Project{Name: prevBeforeEdit.Name, Path: prevBeforeEdit.NewPath, Edit: prevBeforeEdit.NewEdit},
		RelinkExpect{OldPath: prevBeforeEdit.OldPath, OldEdit: prevBeforeEdit.OldEdit, Revision: prevBeforeEdit.Revision},
	); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatalf("expected edit toggle to invalidate earlier preview, got: %v", err)
	}

	// Concurrent two-goroutine race from the same preview: exactly one succeeds, the other gets stale rejection.
	prevRaceD, err := a.previewRelink(Project{Name: "work", Path: dirD, Edit: false})
	if err != nil {
		t.Fatal(err)
	}
	prevRaceE, err := a.previewRelink(Project{Name: "work", Path: dirE, Edit: false})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var errD, errE error
	wg.Add(2)
	go func() {
		defer wg.Done()
		errD = a.relinkProject(
			Project{Name: prevRaceD.Name, Path: prevRaceD.NewPath, Edit: prevRaceD.NewEdit},
			RelinkExpect{OldPath: prevRaceD.OldPath, OldEdit: prevRaceD.OldEdit, Revision: prevRaceD.Revision},
		)
	}()
	go func() {
		defer wg.Done()
		errE = a.relinkProject(
			Project{Name: prevRaceE.Name, Path: prevRaceE.NewPath, Edit: prevRaceE.NewEdit},
			RelinkExpect{OldPath: prevRaceE.OldPath, OldEdit: prevRaceE.OldEdit, Revision: prevRaceE.Revision},
		)
	}()
	wg.Wait()
	if (errD == nil) == (errE == nil) {
		t.Fatalf("expected exactly one concurrent relink to succeed, got errD=%v errE=%v", errD, errE)
	}
	loserErr := errD
	if loserErr == nil {
		loserErr = errE
	}
	if !strings.Contains(loserErr.Error(), "重新预览") {
		t.Fatalf("expected losing concurrent relink to ask for fresh preview, got: %v", loserErr)
	}
}
