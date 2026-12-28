package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestProposalContextShareStatusAndNoUpstreamLeak(t *testing.T) {
	a := testApp(t)
	projDir := t.TempDir()
	realProjDir, e := filepath.EvalSymlinks(projDir)
	if e != nil {
		t.Fatal(e)
	}
	if e := a.project(Project{Name: "my-local-repo", Path: projDir, Edit: true}, false); e != nil {
		t.Fatal(e)
	}

	// Default ShareStatus=false must not send node snapshot or proposal schema upstream.
	s := a.settings()
	if s.ShareStatus {
		t.Fatal("expected ShareStatus default false")
	}
	turnsOff := a.context(s, "请帮我检查 my-local-repo")
	sysOff := turnsOff[0].Content
	if strings.Contains(sysOff, "节点快照") || strings.Contains(sysOff, "以 fleet 标记的 Markdown 代码块") {
		t.Fatalf("ShareStatus=false unexpectedly included status/proposal schema: %s", sysOff)
	}
	if strings.Contains(sysOff, "my-local-repo") || strings.Contains(sysOff, realProjDir) {
		t.Fatalf("ShareStatus=false leaked local project info in system prompt: %s", sysOff)
	}

	// ShareStatus=true includes Project/Model/Timeout read-only schema docs,
	// but MUST NOT automatically add registered local projects or paths to upstream summary/system prompt.
	s.ShareStatus = true
	turnsOn := a.context(s, "请帮我检查 my-local-repo")
	sysOn := turnsOn[0].Content
	for _, want := range []string{"Project", "Model", "Timeout", "仅用于 ask", "health 和 version 为节点级操作", "只读计划模式"} {
		if !strings.Contains(sysOn, want) {
			t.Fatalf("ShareStatus=true system prompt missing %q: %s", want, sysOn)
		}
	}
	for _, forbidden := range []string{"my-local-repo", realProjDir} {
		if strings.Contains(sysOn, forbidden) {
			t.Fatalf("ShareStatus=true system prompt leaked %q upstream: %s", forbidden, sysOn)
		}
	}
	if sum := summary(a); strings.Contains(sum, "my-local-repo") || strings.Contains(sum, realProjDir) {
		t.Fatalf("summary() leaked registered local project upstream: %s", sum)
	}

	// Local UI state exposes registered projects for local verification without sending them upstream.
	st := a.state()
	nodes, _ := st["nodes"].(M)
	local, _ := nodes["local"].(M)
	projects, _ := local["projects"].([]string)
	if !slices.Contains(projects, "desk") || !slices.Contains(projects, "my-local-repo") {
		t.Fatalf("expected local state projects to contain desk and my-local-repo, got %#v", projects)
	}
}

func TestProposalBackendValidationAndExecution(t *testing.T) {
	a := testApp(t)
	projDir := t.TempDir()
	realProjDir, e := filepath.EvalSymlinks(projDir)
	if e != nil {
		t.Fatal(e)
	}
	if e := a.project(Project{Name: "draft-proj", Path: projDir, Edit: true}, false); e != nil {
		t.Fatal(e)
	}

	// Unknown local project must be rejected and never fall back to desk.
	if _, e := a.start(Run{
		ID:    id(),
		Title: "unknown-project",
		Steps: []Step{{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Project: "unknown-proj", Mode: "plan", Timeout: 60, Prompt: "check"}},
	}); e == nil {
		t.Fatal("expected unknown local project to fail")
	}

	// Invalid draft structures must be rejected by checkRun.
	badRuns := []Run{
		{Steps: []Step{
			{Name: "s1", Node: "local", Action: "health", Timeout: 30},
			{Name: "s1", Node: "local", Action: "health", Timeout: 30},
		}},
		{Steps: []Step{
			{Name: "s1", Node: "local", Action: "health", After: []string{"s2"}, Timeout: 30},
			{Name: "s2", Node: "local", Action: "health", Timeout: 30},
		}},
		{Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Project: "draft-proj", Timeout: 14401, Prompt: "check"},
		}},
		{Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Project: "draft-proj", Timeout: -5, Prompt: "check"},
		}},
		{Steps: []Step{
			{Name: "s1", Node: "local", Action: "health", Include: []string{"s0"}, Timeout: 30},
		}},
	}
	for i, r := range badRuns {
		if e := checkRun(&r); e == nil {
			t.Fatalf("badRuns[%d] unexpectedly passed checkRun", i)
		}
	}

	// Verify directory resolution for registered local project in plan mode.
	dirGot, e := a.directory(Step{Node: "local", Action: "ask", Project: "draft-proj", Mode: "plan"})
	if e != nil || dirGot != realProjDir {
		t.Fatalf("expected directory %q, got %q (err=%v)", realProjDir, dirGot, e)
	}

	if runtime.GOOS != "linux" {
		return
	}

	// On Linux, execute a real multi-step local run with Project/Model/Timeout/After/Include
	// and verify the fake CLI receives exact cwd, --model, read-only plan mode, and included output.
	binDir := t.TempDir()
	tracePath := filepath.Join(binDir, "claude-trace.jsonl")
	fakeClaude := `#!/usr/bin/env python3
import json, os, sys
prompt = sys.stdin.read()
with open(os.environ["CLAUDE_TRACE"], "a", encoding="utf-8") as f:
    f.write(json.dumps({"cwd": os.getcwd(), "argv": sys.argv[1:], "prompt": prompt}) + "\n")
print(json.dumps({"result": "step-ok:" + os.path.basename(os.getcwd())}))
`
	if e := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("CLAUDE_TRACE", tracePath)

	runID := id()
	_, e = a.start(Run{
		ID:    runID,
		Title: "聊天草案",
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Project: "draft-proj", Model: "claude-sonnet-4-5", Mode: "plan", Timeout: 120, Prompt: "inspect step one"},
			{Name: "s2", Node: "local", Action: "health", Timeout: 45, After: []string{"s1"}},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Project: "draft-proj", Model: "claude-haiku-4-5", Mode: "plan", Timeout: 90, Include: []string{"s1"}, After: []string{"s2"}, Prompt: "summarize step three"},
		},
	})
	if e != nil {
		t.Fatal(e)
	}
	a.wg.Wait()

	var saved Run
	if !a.load("runs", runID, &saved) {
		t.Fatal("run not persisted")
	}
	if saved.State != "success" {
		t.Fatalf("expected run success, got %+v", saved)
	}
	if saved.Steps[0].Project != "draft-proj" || saved.Steps[0].Model != "claude-sonnet-4-5" || saved.Steps[0].Timeout != 120 || saved.Steps[0].Mode != "plan" {
		t.Fatalf("persisted step 1 fields drifted: %+v", saved.Steps[0])
	}
	if saved.Steps[2].Project != "draft-proj" || saved.Steps[2].Model != "claude-haiku-4-5" || saved.Steps[2].Timeout != 90 || saved.Steps[2].Mode != "plan" {
		t.Fatalf("persisted step 3 fields drifted: %+v", saved.Steps[2])
	}

	rawTrace, e := os.ReadFile(tracePath)
	if e != nil {
		t.Fatal(e)
	}
	lines := strings.Split(strings.TrimSpace(string(rawTrace)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 claude invocations, got %d: %s", len(lines), string(rawTrace))
	}
	type traceRec struct {
		Cwd    string   `json:"cwd"`
		Argv   []string `json:"argv"`
		Prompt string   `json:"prompt"`
	}
	var rec1, rec2 traceRec
	if e := json.Unmarshal([]byte(lines[0]), &rec1); e != nil {
		t.Fatal(e)
	}
	if e := json.Unmarshal([]byte(lines[1]), &rec2); e != nil {
		t.Fatal(e)
	}
	if rec1.Cwd != realProjDir || rec2.Cwd != realProjDir {
		t.Fatalf("expected cwd %q, got %q and %q", realProjDir, rec1.Cwd, rec2.Cwd)
	}
	if !slices.Contains(rec1.Argv, "--model") || !slices.Contains(rec1.Argv, "claude-sonnet-4-5") {
		t.Fatalf("step 1 missing --model claude-sonnet-4-5: %v", rec1.Argv)
	}
	if !slices.Contains(rec2.Argv, "--model") || !slices.Contains(rec2.Argv, "claude-haiku-4-5") {
		t.Fatalf("step 3 missing --model claude-haiku-4-5: %v", rec2.Argv)
	}
	for idx, argv := range [][]string{rec1.Argv, rec2.Argv} {
		if !slices.Contains(argv, "plan") || slices.Contains(argv, "acceptEdits") {
			t.Fatalf("invocation %d not read-only plan mode: %v", idx+1, argv)
		}
	}
	if !strings.Contains(rec2.Prompt, `"source":"s1"`) || !strings.Contains(rec2.Prompt, "step-ok:") {
		t.Fatalf("step 3 prompt did not receive s1 Include payload: %s", rec2.Prompt)
	}
}
