package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

type retryCallRecord struct {
	Key    string   `json:"key"`
	Cwd    string   `json:"cwd"`
	Argv   []string `json:"argv"`
	Prompt string   `json:"prompt"`
}

// TestRetryFixtureHelper acts as a synthetic local CLI executable on both
// Linux and Windows when FLEET_RETRY_FIXTURE=1 is set.
func TestRetryFixtureHelper(t *testing.T) {
	if os.Getenv("FLEET_RETRY_FIXTURE") != "1" {
		return
	}
	dir := os.Getenv("FLEET_RETRY_DIR")
	raw, _ := io.ReadAll(os.Stdin)
	prompt := string(raw)
	fields := strings.Fields(prompt)
	key := ""
	if len(fields) > 0 {
		key = fields[0]
	}
	cwd, _ := os.Getwd()
	if realCwd, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = realCwd
	}

	// Capture only the args passed after "--" by our test shim.
	argv := []string{}
	for i, arg := range os.Args {
		if arg == "--" {
			argv = os.Args[i+1:]
			break
		}
	}

	if dir != "" {
		rec := retryCallRecord{Key: key, Cwd: cwd, Argv: argv, Prompt: prompt}
		line, _ := json.Marshal(rec)
		f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}

	switch key {
	case "RETRY_STEP_A":
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "SYNTH_RECEIPT_A_OK"})
		os.Exit(0)
	case "RETRY_STEP_B":
		marker := filepath.Join(dir, "step_b_failed_once")
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			_ = os.WriteFile(marker, []byte("1"), 0600)
			_, _ = os.Stderr.WriteString("transient failure\n")
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "SYNTH_RECEIPT_B_OK"})
		os.Exit(0)
	case "RETRY_STEP_C":
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "SYNTH_RECEIPT_C_OK"})
		os.Exit(0)
	case "RETRY_STEP_C_FAIL_ONCE":
		marker := filepath.Join(dir, "step_c_failed_once")
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			_ = os.WriteFile(marker, []byte("1"), 0600)
			_, _ = os.Stderr.WriteString("transient failure C\n")
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "SYNTH_RECEIPT_C2_OK"})
		os.Exit(0)
	case "RETRY_STEP_FAIL_ALWAYS":
		os.Exit(1)
	case "RETRY_STEP_HOLD":
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "hold.started"), []byte("1"), 0600)
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(filepath.Join(dir, "hold.release")); err == nil {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "SYNTH_RECEIPT_HOLD_OK"})
		os.Exit(0)
	default:
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "SYNTH_DEFAULT_OK"})
		os.Exit(0)
	}
}

func writeRetryStub(binDir, name, testExe string) error {
	if runtime.GOOS == "windows" {
		script := fmt.Sprintf("@echo off\r\nset FLEET_RETRY_FIXTURE=1\r\n\"%s\" -test.run=TestRetryFixtureHelper -- %%*\r\n", testExe)
		return os.WriteFile(filepath.Join(binDir, name+".cmd"), []byte(script), 0700)
	}
	script := fmt.Sprintf("#!/bin/sh\nFLEET_RETRY_FIXTURE=1 exec %q -test.run=TestRetryFixtureHelper -- \"$@\"\n", testExe)
	return os.WriteFile(filepath.Join(binDir, name), []byte(script), 0700)
}

func setupRetryFixture(t *testing.T) (binDir, traceDir string) {
	t.Helper()
	binDir = t.TempDir()
	traceDir = t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRetryStub(binDir, "claude", exe); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEET_RETRY_DIR", traceDir)
	return binDir, traceDir
}

func readRetryCalls(t *testing.T, traceDir string) []retryCallRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(traceDir, "calls.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []retryCallRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec retryCallRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid call record %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func waitRunDone(t *testing.T, a *App, runID string, timeout time.Duration) Run {
	t.Helper()
	var r Run
	waitForCondition(t, "run "+runID+" to finish", timeout, func() bool {
		return a.load("runs", runID, &r) && r.State != "running" && r.State != "queued"
	})
	return r
}

func TestSafeRetryThreeStepLocalReadOnlyWorkflow(t *testing.T) {
	_, traceDir := setupRetryFixture(t)
	appDir := t.TempDir()
	projDir := t.TempDir()
	realProjDir, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		t.Fatal(err)
	}

	a, err := openApp(appDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if a != nil {
			a.close()
		}
	}()

	if err := a.project(Project{Name: "alpha-ro", Path: projDir, Edit: false}, false); err != nil {
		t.Fatal(err)
	}

	origID := id()
	origRun := Run{
		ID:    origID,
		Title: "三步只读分析",
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Model: "claude-sonnet-4-5", Mode: "plan", Project: "alpha-ro", Timeout: 120, Prompt: "RETRY_STEP_A 检查模块A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Model: "claude-sonnet-4-5", Mode: "plan", Project: "alpha-ro", Timeout: 180, Prompt: "RETRY_STEP_B 检查模块B", After: []string{"s1"}},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Model: "claude-haiku-4-5", Mode: "plan", Project: "alpha-ro", Timeout: 90, Prompt: "RETRY_STEP_C 汇总A与B", Include: []string{"s1", "s2"}},
		},
	}
	if _, err := a.start(origRun); err != nil {
		t.Fatal(err)
	}
	afterFirst := waitRunDone(t, a, origID, 15*time.Second)
	if afterFirst.State != "failed" {
		t.Fatalf("want initial run failed, got %s", afterFirst.State)
	}
	if afterFirst.Results["s1"].State != "success" || afterFirst.Results["s2"].State != "failed" || afterFirst.Results["s3"].State != "blocked" {
		t.Fatalf("unexpected initial step states: %+v", afterFirst.Results)
	}
	origSnapshotBytes, _ := json.Marshal(afterFirst)

	callsBeforePreview := readRetryCalls(t, traceDir)
	if len(callsBeforePreview) != 2 {
		t.Fatalf("expected 2 calls (A, B) before retry, got %d", len(callsBeforePreview))
	}

	// Preview must not execute anything or create any run.
	prev, err := a.previewRetry(origID)
	if err != nil {
		t.Fatalf("previewRetry failed: %v", err)
	}
	if prev.SourceRunID != origID || prev.ReuseCount != 1 || prev.RerunCount != 2 || prev.Fingerprint == "" {
		t.Fatalf("unexpected preview summary: %+v", prev)
	}
	if prev.Steps[0].Decision != "reuse" || prev.Steps[0].ReceiptRunID != origID {
		t.Fatalf("expected s1 reuse from %s, got %+v", origID, prev.Steps[0])
	}
	if prev.Steps[1].Decision != "rerun" || prev.Steps[2].Decision != "rerun" {
		t.Fatalf("expected s2/s3 rerun, got %+v %+v", prev.Steps[1], prev.Steps[2])
	}
	if prev.Steps[1].Model != "claude-sonnet-4-5" || prev.Steps[1].Timeout != 180 || prev.Steps[1].Workdir != realProjDir {
		t.Fatalf("step s2 metadata not preserved: %+v", prev.Steps[1])
	}
	if prev.Steps[2].Model != "claude-haiku-4-5" || prev.Steps[2].Timeout != 90 || len(prev.Steps[2].Include) != 2 {
		t.Fatalf("step s3 metadata not preserved: %+v", prev.Steps[2])
	}
	if len(entries[Run](a, "runs")) != 1 || len(readRetryCalls(t, traceDir)) != 2 {
		t.Fatalf("preview must have zero side effects")
	}

	// Execute retry with explicit confirmation fingerprint.
	retryID := id()
	gotID, err := a.retryFailed(origID, retryID, prev.Fingerprint)
	if err != nil {
		t.Fatalf("retryFailed failed: %v", err)
	}
	if gotID != retryID || gotID == origID {
		t.Fatalf("unexpected retry run id: %s (orig=%s)", gotID, origID)
	}
	retryDone := waitRunDone(t, a, retryID, 15*time.Second)
	if retryDone.State != "success" {
		t.Fatalf("want retry run success, got %s (results=%+v)", retryDone.State, retryDone.Results)
	}
	if retryDone.RetryOf != origID {
		t.Fatalf("want RetryOf=%s, got %s", origID, retryDone.RetryOf)
	}

	// Verify A reused, B & C executed with fresh non-colliding ExecIDs.
	resA := retryDone.Results["s1"]
	resB := retryDone.Results["s2"]
	resC := retryDone.Results["s3"]
	if resA.ReusedFrom != origID || resA.Output != "SYNTH_RECEIPT_A_OK" || resA.ExecID != afterFirst.Results["s1"].ExecID {
		t.Fatalf("s1 should reuse verified receipt from orig run: %+v", resA)
	}
	if resB.ReusedFrom != "" || resB.ExecID == "" || resB.ExecID == afterFirst.Results["s2"].ExecID {
		t.Fatalf("s2 should have fresh non-colliding ExecID: new=%+v orig=%+v", resB, afterFirst.Results["s2"])
	}
	if resC.ReusedFrom != "" || resC.ExecID == "" || resC.ExecID == resB.ExecID || resC.ExecID == resA.ExecID {
		t.Fatalf("s3 should have unique ExecID: %+v", resC)
	}

	// Verify total CLI invocations: A=1, B=2, C=1.
	allCalls := readRetryCalls(t, traceDir)
	counts := map[string]int{}
	var callB2, callC retryCallRecord
	for _, c := range allCalls {
		counts[c.Key]++
		if c.Key == "RETRY_STEP_B" {
			callB2 = c
		}
		if c.Key == "RETRY_STEP_C" {
			callC = c
		}
	}
	if counts["RETRY_STEP_A"] != 1 || counts["RETRY_STEP_B"] != 2 || counts["RETRY_STEP_C"] != 1 {
		t.Fatalf("unexpected CLI invocation counts: %+v", counts)
	}

	// Verify C received both A and B receipts via Include, in original workdir, read-only, with original model.
	if !strings.Contains(callC.Prompt, `"source":"s1"`) || !strings.Contains(callC.Prompt, `"data":"SYNTH_RECEIPT_A_OK"`) {
		t.Fatalf("step C did not receive reused receipt A: %s", callC.Prompt)
	}
	if !strings.Contains(callC.Prompt, `"source":"s2"`) || !strings.Contains(callC.Prompt, `"data":"SYNTH_RECEIPT_B_OK"`) {
		t.Fatalf("step C did not receive retried receipt B: %s", callC.Prompt)
	}
	if callB2.Cwd != realProjDir || callC.Cwd != realProjDir {
		t.Fatalf("workdir not preserved: B=%s C=%s want=%s", callB2.Cwd, callC.Cwd, realProjDir)
	}
	argStrB := strings.Join(callB2.Argv, " ")
	argStrC := strings.Join(callC.Argv, " ")
	if !strings.Contains(argStrB, "--permission-mode plan") || !strings.Contains(argStrB, "--model claude-sonnet-4-5") {
		t.Fatalf("step B did not preserve read-only mode/model: %s", argStrB)
	}
	if !strings.Contains(argStrC, "--permission-mode plan") || !strings.Contains(argStrC, "--model claude-haiku-4-5") {
		t.Fatalf("step C did not preserve read-only mode/model: %s", argStrC)
	}

	// Verify original run remained completely immutable in bbolt.
	var origReloaded Run
	if !a.load("runs", origID, &origReloaded) {
		t.Fatal("original run missing")
	}
	reloadedBytes, _ := json.Marshal(origReloaded)
	if !bytes.Equal(origSnapshotBytes, reloadedBytes) {
		t.Fatalf("original run mutated!\nbefore: %s\nafter:  %s", origSnapshotBytes, reloadedBytes)
	}

	// Restart recovery: close and reopen DB, both runs persist and remain inspectable.
	a.close()
	a = nil
	a2, err := openApp(appDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.close()
	var r1, r2 Run
	if !a2.load("runs", origID, &r1) || !a2.load("runs", retryID, &r2) {
		t.Fatal("both original and retry runs must persist across restart")
	}
	if r1.State != "failed" || r2.State != "success" || r2.RetryOf != origID || r2.Results["s1"].ReusedFrom != origID {
		t.Fatalf("restart state mismatch: r1=%+v r2=%+v", r1, r2)
	}
}

func TestSafeRetryIgnoresUntrustedUIPayload(t *testing.T) {
	_, traceDir := setupRetryFixture(t)
	a := testApp(t)
	a.host = "127.0.0.1:5657"
	h := a.handler()

	origID := id()
	nowSec := time.Now().Unix()
	deskDir := filepath.Join(a.dir, "desk")
	src := Run{
		ID:           origID,
		Title:        "真实原任务",
		State:        "failed",
		At:           now(),
		Updated:      now(),
		ProjectPaths: map[string]string{"desk": deskDir},
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_A 真实指令"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_C 真实汇总", Include: []string{"s1"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Node: "local", Agent: "claude", Output: "TRUSTED_SERVER_RECEIPT_A", Started: nowSec - 2, Checked: nowSec - 1, ExecID: id(), Workdir: deskDir},
			"s2": {State: "failed", Node: "local", Agent: "claude", Output: "boom", Started: nowSec - 1, Checked: nowSec, ExecID: id(), Workdir: deskDir},
		},
	}
	if err := a.save("runs", origID, src); err != nil {
		t.Fatal(err)
	}

	prev, err := a.previewRetry(origID)
	if err != nil {
		t.Fatal(err)
	}

	// Send forged Run fields alongside valid ID/Key/Text to /api/retryFailed.
	newID := id()
	body, _ := json.Marshal(map[string]any{
		"ID":   origID,
		"Key":  newID,
		"Text": prev.Fingerprint,
		"Run": map[string]any{
			"ID":    origID,
			"Title": "FORGED_TITLE",
			"Steps": []Step{{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "edit", Project: "desk", Timeout: 10, Prompt: "FORGED_PROMPT"}},
			"Results": map[string]Result{
				"s1": {State: "success", Node: "local", Agent: "claude", Output: "FORGED_OUTPUT_POISON", Started: 1, Checked: 2},
			},
		},
	})
	req := httptest.NewRequest("POST", "http://"+a.host+"/api/retryFailed", bytes.NewReader(body))
	req.Header.Set("Origin", "http://"+a.host)
	req.Header.Set("X-Fleet", a.token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	done := waitRunDone(t, a, newID, 15*time.Second)
	if done.State != "success" || done.Results["s1"].Output != "TRUSTED_SERVER_RECEIPT_A" {
		t.Fatalf("forged payload affected execution: %+v", done)
	}
	calls := readRetryCalls(t, traceDir)
	if len(calls) != 1 || !strings.Contains(calls[0].Prompt, "TRUSTED_SERVER_RECEIPT_A") || strings.Contains(calls[0].Prompt, "FORGED") {
		t.Fatalf("unexpected CLI calls after forged payload: %+v", calls)
	}
}

func TestSafeRetryIneligibleCases(t *testing.T) {
	setupRetryFixture(t)
	a := testApp(t)
	nowSec := time.Now().Unix()

	baseSteps := []Step{
		{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_A"},
		{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_C", Include: []string{"s1"}},
	}

	cases := []struct {
		name    string
		run     Run
		wantSub string
	}{
		{
			name: "no_succeeded_steps",
			run: Run{
				ID: id(), Title: "无成功步骤", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
					"s2": {State: "blocked", Node: "local", Agent: "claude"},
				},
			},
			wantSub: "没有可复用的已完成步骤",
		},
		{
			name: "success_missing_output_receipt",
			run: Run{
				ID: id(), Title: "缺输出凭据", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "   ", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "缺少有效输出收据",
		},
		{
			name: "success_missing_timestamps",
			run: Run{
				ID: id(), Title: "缺时间戳凭据", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: 0, Checked: 0},
					"s2": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "缺少有效执行时间凭据",
		},
		{
			name: "success_mismatched_agent",
			run: Run{
				ID: id(), Title: "Agent不匹配", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "codex", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "Agent 信息与步骤定义不符",
		},
		{
			name: "transitive_dep_failed",
			run: Run{
				ID: id(), Title: "依赖状态不一致", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "上游依赖 s1 未确认成功",
		},
		{
			name: "missing_step_result",
			run: Run{
				ID: id(), Title: "缺步骤记录", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
				},
			},
			wantSub: "缺少执行记录",
		},
		{
			name: "running_run",
			run: Run{
				ID: id(), Title: "运行中", State: "running", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "running", Node: "local", Agent: "claude", Started: nowSec - 1},
				},
			},
			wantSub: "仍在执行中",
		},
		{
			name: "uncertain_run",
			run: Run{
				ID: id(), Title: "待核对", State: "uncertain", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "uncertain", Node: "local", Agent: "claude", Started: nowSec - 1},
				},
			},
			wantSub: "待核对",
		},
		{
			name: "uncertain_step",
			run: Run{
				ID: id(), Title: "步骤待核对", State: "failed", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "uncertain", Node: "local", Agent: "claude", Started: nowSec - 1},
				},
			},
			wantSub: "状态不确定",
		},
		{
			name: "remote_step",
			run: Run{
				ID: id(), Title: "远端流程", State: "failed", At: now(), Updated: now(),
				Steps: []Step{
					{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "A"},
					{Name: "s2", Node: "alpha", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "B", After: []string{"s1"}},
				},
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "failed", Node: "alpha", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "远端节点步骤",
		},
		{
			name: "loop_run",
			run: Run{
				ID: id(), Title: "循环任务", State: "failed", LoopID: id(), At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "循环任务暂不支持",
		},
		{
			name: "edit_step",
			run: Run{
				ID: id(), Title: "编辑流程", State: "failed", At: now(), Updated: now(),
				Steps: []Step{
					{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "A"},
					{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "edit", Project: "proj", Timeout: 60, Prompt: "B", After: []string{"s1"}},
				},
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "failed", Node: "local", Agent: "claude", Output: "err", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "允许编辑的步骤",
		},
		{
			name: "all_succeeded",
			run: Run{
				ID: id(), Title: "全部完成", State: "success", At: now(), Updated: now(), Steps: baseSteps,
				Results: map[string]Result{
					"s1": {State: "success", Node: "local", Agent: "claude", Output: "ok1", Started: nowSec - 2, Checked: nowSec - 1},
					"s2": {State: "success", Node: "local", Agent: "claude", Output: "ok2", Started: nowSec - 1, Checked: nowSec},
				},
			},
			wantSub: "所有步骤均已完成",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := a.save("runs", tc.run.ID, tc.run); err != nil {
				t.Fatal(err)
			}
			_, err := a.previewRetry(tc.run.ID)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}

func TestSafeRetryProjectScopePermissionAndStalePreview(t *testing.T) {
	setupRetryFixture(t)
	a := testApp(t)

	dir1 := t.TempDir()
	dir2 := t.TempDir()
	realDir1, _ := filepath.EvalSymlinks(dir1)
	if err := a.project(Project{Name: "scoped", Path: dir1, Edit: false}, false); err != nil {
		t.Fatal(err)
	}

	nowSec := time.Now().Unix()
	srcID := id()
	src := Run{
		ID:           srcID,
		Title:        "项目范围检查",
		State:        "failed",
		At:           now(),
		Updated:      now(),
		ProjectPaths: map[string]string{"scoped": realDir1},
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "scoped", Timeout: 60, Prompt: "RETRY_STEP_A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "scoped", Timeout: 60, Prompt: "RETRY_STEP_C", Include: []string{"s1"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Node: "local", Agent: "claude", Output: "A_OK", Started: nowSec - 2, Checked: nowSec - 1, Workdir: realDir1},
			"s2": {State: "failed", Node: "local", Agent: "claude", Output: "B_ERR", Started: nowSec - 1, Checked: nowSec, Workdir: realDir1},
		},
	}
	if err := a.save("runs", srcID, src); err != nil {
		t.Fatal(err)
	}

	// Capture valid preview first.
	prev, err := a.previewRetry(srcID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Toggle project Edit (revises project revision) -> stale preview must be rejected!
	if err := a.project(Project{Name: "scoped", Path: dir1, Edit: true}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.retryFailed(srcID, id(), prev.Fingerprint); err == nil || !strings.Contains(err.Error(), "预览已失效") {
		t.Fatalf("expected stale preview error after project revision change, got: %v", err)
	}

	// 2. Relink project to dir2 -> preview & retry must both reject because path moved!
	relinkPrev, err := a.previewRelink(Project{Name: "scoped", Path: dir2, Edit: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.relinkProject(Project{Name: "scoped", Path: dir2, Edit: false}, RelinkExpect{OldPath: relinkPrev.OldPath, OldEdit: relinkPrev.OldEdit, Revision: relinkPrev.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(srcID); err == nil || !strings.Contains(err.Error(), "与原运行目录不一致") {
		t.Fatalf("expected moved/relinked rejection, got: %v", err)
	}

	// 3. Remove project completely (permission revoked) -> must reject, never fall back to desk!
	if err := a.project(Project{Name: "scoped"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(srcID); err == nil || !strings.Contains(err.Error(), "已移除或未授权") {
		t.Fatalf("expected revoked project rejection, got: %v", err)
	}

	// 4. Re-register at dir1, then delete dir1 on disk -> must reject unreachable dir!
	removable := filepath.Join(t.TempDir(), "vanish")
	if err := os.MkdirAll(removable, 0700); err != nil {
		t.Fatal(err)
	}
	realRemovable, _ := filepath.EvalSymlinks(removable)
	if err := a.project(Project{Name: "vanish", Path: removable, Edit: false}, false); err != nil {
		t.Fatal(err)
	}
	src2ID := id()
	src2 := src
	src2.ID = src2ID
	src2.ProjectPaths = map[string]string{"vanish": realRemovable}
	src2.Steps = []Step{
		{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "vanish", Timeout: 60, Prompt: "A"},
		{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "vanish", Timeout: 60, Prompt: "B", After: []string{"s1"}},
	}
	src2.Results = map[string]Result{
		"s1": {State: "success", Node: "local", Agent: "claude", Output: "A_OK", Started: nowSec - 2, Checked: nowSec - 1, Workdir: realRemovable},
		"s2": {State: "failed", Node: "local", Agent: "claude", Output: "B_ERR", Started: nowSec - 1, Checked: nowSec, Workdir: realRemovable},
	}
	if err := a.save("runs", src2ID, src2); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(removable); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(src2ID); err == nil || !strings.Contains(err.Error(), "目录不可达") {
		t.Fatalf("expected unreachable directory rejection, got: %v", err)
	}
}

func TestSafeRetryDuplicateClickConcurrencyAndCancel(t *testing.T) {
	_, traceDir := setupRetryFixture(t)
	a := testApp(t)
	nowSec := time.Now().Unix()

	srcID := id()
	deskDir := filepath.Join(a.dir, "desk")
	src := Run{
		ID:           srcID,
		Title:        "并发与取消测试",
		State:        "failed",
		At:           now(),
		Updated:      now(),
		ProjectPaths: map[string]string{"desk": deskDir},
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_HOLD", After: []string{"s1"}},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_C", Include: []string{"s1", "s2"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Node: "local", Agent: "claude", Output: "A_OK", Started: nowSec - 2, Checked: nowSec - 1, ExecID: id(), Workdir: deskDir},
			"s2": {State: "failed", Node: "local", Agent: "claude", Output: "B_ERR", Started: nowSec - 1, Checked: nowSec, ExecID: id(), Workdir: deskDir},
			"s3": {State: "blocked", Node: "local", Agent: "claude"},
		},
	}
	if err := a.save("runs", srcID, src); err != nil {
		t.Fatal(err)
	}

	prev, err := a.previewRetry(srcID)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate rapid duplicate clicks with the same newRunID concurrently.
	sharedRetryID := id()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	ids := make(chan string, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rid, e := a.retryFailed(srcID, sharedRetryID, prev.Fingerprint)
			if e != nil {
				errs <- e
			} else {
				ids <- rid
			}
		}()
	}
	wg.Wait()
	close(errs)
	close(ids)
	for e := range errs {
		t.Fatalf("unexpected error on idempotent duplicate click: %v", e)
	}
	for rid := range ids {
		if rid != sharedRetryID {
			t.Fatalf("expected idempotent id %s, got %s", sharedRetryID, rid)
		}
	}

	// Wait for step s2 (RETRY_STEP_HOLD) to start.
	waitForSignalFile(t, traceDir, "hold.started", 10*time.Second)

	// A second concurrent retry with a DIFFERENT newRunID must be rejected while first retry is active.
	if _, err := a.retryFailed(srcID, id(), prev.Fingerprint); err == nil || !strings.Contains(err.Error(), "正在执行的重试") {
		t.Fatalf("expected concurrent retry rejection, got: %v", err)
	}

	// Reusing sharedRetryID with a different fingerprint must be rejected as collision.
	if _, err := a.retryFailed(srcID, sharedRetryID, "deadbeef"); err == nil || !strings.Contains(err.Error(), "已使用") {
		t.Fatalf("expected ID collision rejection, got: %v", err)
	}

	// Cancel the active retry run -> retry run becomes cancelled, original run stays untouched.
	if err := a.control(sharedRetryID, "cancel"); err != nil {
		t.Fatal(err)
	}
	cancelledRun := waitRunDone(t, a, sharedRetryID, 10*time.Second)
	if cancelledRun.State != "cancelled" {
		t.Fatalf("expected cancelled state, got %s", cancelledRun.State)
	}
	if cancelledRun.Results["s1"].State != "success" || cancelledRun.Results["s1"].ReusedFrom != srcID {
		t.Fatalf("reused step s1 should remain intact after cancel: %+v", cancelledRun.Results["s1"])
	}
	var origAfterCancel Run
	if !a.load("runs", srcID, &origAfterCancel) || origAfterCancel.State != "failed" {
		t.Fatalf("original run should remain untouched after cancel: %+v", origAfterCancel)
	}
}

func TestSafeRetryMissingOriginalAgentRefused(t *testing.T) {
	// Empty PATH so original agent CLI cannot be found (and do not fall back to another agent).
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	a := testApp(t)
	nowSec := time.Now().Unix()

	srcID := id()
	deskDir := filepath.Join(a.dir, "desk")
	src := Run{
		ID:           srcID,
		Title:        "缺失原Agent测试",
		State:        "failed",
		At:           now(),
		Updated:      now(),
		ProjectPaths: map[string]string{"desk": deskDir},
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "codex", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "B", After: []string{"s1"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Node: "local", Agent: "claude", Output: "A_OK", Started: nowSec - 2, Checked: nowSec - 1, Workdir: deskDir},
			"s2": {State: "failed", Node: "local", Agent: "codex", Output: "B_ERR", Started: nowSec - 1, Checked: nowSec, Workdir: deskDir},
		},
	}
	if err := a.save("runs", srcID, src); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(srcID); err == nil || !strings.Contains(err.Error(), "禁止切换为其他 Agent") {
		t.Fatalf("expected missing original agent rejection, got: %v", err)
	}
}

func TestSafeRetryLegacyDBUpgradeSameAndRelinkedAlias(t *testing.T) {
	_, traceDir := setupRetryFixture(t)
	appDir := t.TempDir()
	dirOld := t.TempDir()
	dirNew := t.TempDir()

	// Seed a database using the exact previous-version JSON schema (no ProjectPaths,
	// no Workdir, no ExecID, no ReusedFrom, no RetryOf, no RetryFingerprint).
	a1, err := openApp(appDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a1.project(Project{Name: "work", Path: dirOld, Edit: false}, false); err != nil {
		t.Fatal(err)
	}
	nowSec := time.Now().Unix()
	legacyWorkID := id()
	legacyWorkJSON := map[string]any{
		"ID":      legacyWorkID,
		"Title":   "上版旧记录-work",
		"Alias":   "",
		"Remote":  "",
		"State":   "failed",
		"Error":   "",
		"At":      now(),
		"Updated": now(),
		"Steps": []map[string]any{
			{"Name": "s1", "Node": "local", "Agent": "claude", "Action": "ask", "Model": "", "Mode": "plan", "Project": "work", "Prompt": "RETRY_STEP_A", "Timeout": 60},
			{"Name": "s2", "Node": "local", "Agent": "claude", "Action": "ask", "Model": "", "Mode": "plan", "Project": "work", "Prompt": "RETRY_STEP_B", "Timeout": 60, "After": []string{"s1"}},
			{"Name": "s3", "Node": "local", "Agent": "claude", "Action": "ask", "Model": "", "Mode": "plan", "Project": "work", "Prompt": "RETRY_STEP_C", "Timeout": 60, "Include": []string{"s1", "s2"}},
		},
		"Results": map[string]map[string]any{
			"s1": {"State": "success", "Output": "OLD_DIR_RECEIPT_A", "Node": "local", "Agent": "claude", "Started": nowSec - 3, "Checked": nowSec - 2},
			"s2": {"State": "failed", "Output": "boom", "Node": "local", "Agent": "claude", "Started": nowSec - 2, "Checked": nowSec - 1},
			"s3": {"State": "blocked", "Output": "", "Node": "local", "Agent": "claude", "Started": 0, "Checked": 0},
		},
	}
	if err := a1.save("runs", legacyWorkID, legacyWorkJSON); err != nil {
		t.Fatal(err)
	}
	legacyDeskID := id()
	legacyDeskJSON := map[string]any{
		"ID":      legacyDeskID,
		"Title":   "上版旧记录-desk",
		"State":   "failed",
		"At":      now(),
		"Updated": now(),
		"Steps": []map[string]any{
			{"Name": "s1", "Node": "local", "Agent": "claude", "Action": "ask", "Mode": "plan", "Project": "desk", "Prompt": "RETRY_STEP_A", "Timeout": 60},
			{"Name": "s2", "Node": "local", "Agent": "claude", "Action": "ask", "Mode": "plan", "Project": "desk", "Prompt": "RETRY_STEP_C", "Timeout": 60, "Include": []string{"s1"}},
		},
		"Results": map[string]map[string]any{
			"s1": {"State": "success", "Output": "OLD_DESK_RECEIPT_A", "Node": "local", "Agent": "claude", "Started": nowSec - 2, "Checked": nowSec - 1},
			"s2": {"State": "failed", "Output": "boom", "Node": "local", "Agent": "claude", "Started": nowSec - 1, "Checked": nowSec},
		},
	}
	if err := a1.save("runs", legacyDeskID, legacyDeskJSON); err != nil {
		t.Fatal(err)
	}
	a1.close()

	// Upgrade: reopen the same database with current version.
	a, err := openApp(appDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()

	// 1. Even with the SAME alias pointing to the exact same directory, missing historical scope must be refused.
	if _, err := a.previewRetry(legacyWorkID); err == nil || !strings.Contains(err.Error(), "工作目录快照") {
		t.Fatalf("expected legacy work run with same alias to be refused for missing scope snapshot, got: %v", err)
	}
	if _, err := a.retryFailed(legacyWorkID, id(), "fakefp"); err == nil || !strings.Contains(err.Error(), "工作目录快照") {
		t.Fatalf("expected retryFailed on legacy work run to be refused, got: %v", err)
	}
	if _, err := a.previewRetry(legacyDeskID); err == nil || !strings.Contains(err.Error(), "工作目录快照") {
		t.Fatalf("expected legacy desk run to be refused for missing scope snapshot, got: %v", err)
	}

	// 2. Relink alias "work" via normal previewRelink/relinkProject to another directory -> MUST STILL BE REFUSED!
	rp, err := a.previewRelink(Project{Name: "work", Path: dirNew, Edit: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.relinkProject(Project{Name: "work", Path: dirNew, Edit: false}, RelinkExpect{OldPath: rp.OldPath, OldEdit: rp.OldEdit, Revision: rp.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(legacyWorkID); err == nil || !strings.Contains(err.Error(), "工作目录快照") {
		t.Fatalf("expected legacy work run after relink to be refused (never execute B/C in new dir), got: %v", err)
	}
	if _, err := a.retryFailed(legacyWorkID, id(), "fakefp"); err == nil || !strings.Contains(err.Error(), "工作目录快照") {
		t.Fatalf("expected retryFailed after relink on legacy work run to be refused, got: %v", err)
	}
	if len(readRetryCalls(t, traceDir)) != 0 {
		t.Fatalf("expected 0 CLI calls for refused legacy runs, got %d", len(readRetryCalls(t, traceDir)))
	}
	if len(entries[Run](a, "runs")) != 2 {
		t.Fatalf("expected no new runs created, got %d", len(entries[Run](a, "runs")))
	}
}

func TestSafeRetryDeskScopeMissingBlockedScopeAndNoWorkdirBackfill(t *testing.T) {
	_, traceDir := setupRetryFixture(t)
	appDir1 := t.TempDir()
	a, err := openApp(appDir1)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()

	// 1. Real default desk workflow saves definite ProjectPaths["desk"] & Workdir, and retries cleanly.
	deskID := id()
	deskRun := Run{
		ID:    deskID,
		Title: "默认desk范围验证",
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_B", After: []string{"s1"}},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "desk", Timeout: 60, Prompt: "RETRY_STEP_C", Include: []string{"s1", "s2"}},
		},
	}
	if _, err := a.start(deskRun); err != nil {
		t.Fatal(err)
	}
	deskFirst := waitRunDone(t, a, deskID, 15*time.Second)
	wantDesk := filepath.Join(appDir1, "desk")
	if deskFirst.ProjectPaths["desk"] != wantDesk {
		t.Fatalf("expected ProjectPaths[desk]=%q, got %+v", wantDesk, deskFirst.ProjectPaths)
	}
	if deskFirst.Results["s1"].Workdir != wantDesk || deskFirst.Results["s2"].Workdir != wantDesk || deskFirst.Results["s3"].Workdir != "" {
		t.Fatalf("unexpected step workdirs on initial desk run: %+v", deskFirst.Results)
	}
	prevDesk, err := a.previewRetry(deskID)
	if err != nil {
		t.Fatalf("valid desk run should be previewable: %v", err)
	}
	deskRetryID := id()
	if _, err := a.retryFailed(deskID, deskRetryID, prevDesk.Fingerprint); err != nil {
		t.Fatal(err)
	}
	deskRetryDone := waitRunDone(t, a, deskRetryID, 15*time.Second)
	if deskRetryDone.State != "success" || deskRetryDone.ProjectPaths["desk"] != wantDesk {
		t.Fatalf("desk retry failed or lost ProjectPaths[desk]: %+v", deskRetryDone)
	}
	if deskRetryDone.Results["s1"].Workdir != wantDesk || deskRetryDone.Results["s2"].Workdir != wantDesk || deskRetryDone.Results["s3"].Workdir != wantDesk {
		t.Fatalf("desk retry did not preserve workdirs: %+v", deskRetryDone.Results)
	}

	// 2. If desk run record is loaded under a DIFFERENT appDir (desk moved), previewRetry must refuse.
	appDir2 := t.TempDir()
	a2, err := openApp(appDir2)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.close()
	if err := a2.save("runs", deskFirst.ID, deskFirst); err != nil {
		t.Fatal(err)
	}
	if _, err := a2.previewRetry(deskFirst.ID); err == nil || !strings.Contains(err.Error(), "默认工作目录（desk）已变化") {
		t.Fatalf("expected moved desk directory to be refused, got: %v", err)
	}

	// 3. Missing blocked-step scope: s1/s2 on workA (present in ProjectPaths), s3 blocked on workB (MISSING in ProjectPaths).
	dirA := t.TempDir()
	dirB := t.TempDir()
	realA, _ := filepath.EvalSymlinks(dirA)
	if err := a.project(Project{Name: "workA", Path: dirA, Edit: false}, false); err != nil {
		t.Fatal(err)
	}
	if err := a.project(Project{Name: "workB", Path: dirB, Edit: false}, false); err != nil {
		t.Fatal(err)
	}
	nowSec := time.Now().Unix()
	missingBlockedID := id()
	missingBlockedRun := Run{
		ID:           missingBlockedID,
		Title:        "缺失受阻步骤范围",
		State:        "failed",
		At:           now(),
		Updated:      now(),
		ProjectPaths: map[string]string{"workA": realA}, // workB intentionally missing!
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "workA", Timeout: 60, Prompt: "A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "workA", Timeout: 60, Prompt: "B", After: []string{"s1"}},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "workB", Timeout: 60, Prompt: "C", Include: []string{"s1", "s2"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Node: "local", Agent: "claude", Output: "A_OK", Started: nowSec - 2, Checked: nowSec - 1, Workdir: realA},
			"s2": {State: "failed", Node: "local", Agent: "claude", Output: "B_ERR", Started: nowSec - 1, Checked: nowSec, Workdir: realA},
			"s3": {State: "blocked", Node: "local", Agent: "claude"},
		},
	}
	if err := a.save("runs", missingBlockedID, missingBlockedRun); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(missingBlockedID); err == nil || !strings.Contains(err.Error(), "s3（workB）的工作目录快照") {
		t.Fatalf("expected missing blocked-step scope to be refused, got: %v", err)
	}

	// 4. Reused step missing Workdir even when ProjectPaths is present -> must refuse (never backfill from live alias).
	missingWorkdirID := id()
	missingWorkdirRun := Run{
		ID:           missingWorkdirID,
		Title:        "复用步骤缺Workdir",
		State:        "failed",
		At:           now(),
		Updated:      now(),
		ProjectPaths: map[string]string{"workA": realA},
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "workA", Timeout: 60, Prompt: "A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "workA", Timeout: 60, Prompt: "B", After: []string{"s1"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Node: "local", Agent: "claude", Output: "A_OK", Started: nowSec - 2, Checked: nowSec - 1, Workdir: ""},
			"s2": {State: "failed", Node: "local", Agent: "claude", Output: "B_ERR", Started: nowSec - 1, Checked: nowSec, Workdir: realA},
		},
	}
	if err := a.save("runs", missingWorkdirID, missingWorkdirRun); err != nil {
		t.Fatal(err)
	}
	if _, err := a.previewRetry(missingWorkdirID); err == nil || !strings.Contains(err.Error(), "缺少原工作目录执行记录") {
		t.Fatalf("expected reused step missing Workdir to be refused, got: %v", err)
	}
	_ = traceDir
}

func TestSafeRetryRepeatedRetryTraceability(t *testing.T) {
	_, traceDir := setupRetryFixture(t)
	appDir := t.TempDir()
	projDir := t.TempDir()
	realProj, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		t.Fatal(err)
	}

	a, err := openApp(appDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()

	if err := a.project(Project{Name: "chain-ro", Path: projDir, Edit: false}, false); err != nil {
		t.Fatal(err)
	}

	// Run 1: A succeeds, B fails once, C blocked.
	run1ID := id()
	if _, err := a.start(Run{
		ID:    run1ID,
		Title: "多轮重试追踪",
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "chain-ro", Timeout: 60, Prompt: "RETRY_STEP_A"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "chain-ro", Timeout: 60, Prompt: "RETRY_STEP_B", After: []string{"s1"}},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Mode: "plan", Project: "chain-ro", Timeout: 60, Prompt: "RETRY_STEP_C_FAIL_ONCE", Include: []string{"s1", "s2"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	run1 := waitRunDone(t, a, run1ID, 15*time.Second)
	if run1.State != "failed" || run1.Results["s1"].State != "success" || run1.Results["s2"].State != "failed" || run1.Results["s3"].State != "blocked" {
		t.Fatalf("unexpected run1 state: %+v", run1.Results)
	}
	run1Snap, _ := json.Marshal(run1)

	// Run 2 (retry of Run 1): A reused from Run 1, B succeeds, C fails once.
	prev1, err := a.previewRetry(run1ID)
	if err != nil {
		t.Fatal(err)
	}
	run2ID := id()
	if _, err := a.retryFailed(run1ID, run2ID, prev1.Fingerprint); err != nil {
		t.Fatal(err)
	}
	run2 := waitRunDone(t, a, run2ID, 15*time.Second)
	if run2.State != "failed" || run2.RetryOf != run1ID {
		t.Fatalf("unexpected run2: state=%s retryOf=%s", run2.State, run2.RetryOf)
	}
	if run2.Results["s1"].ReusedFrom != run1ID || run2.Results["s2"].State != "success" || run2.Results["s3"].State != "failed" {
		t.Fatalf("unexpected run2 results: %+v", run2.Results)
	}
	run2Snap, _ := json.Marshal(run2)

	// Run 3 (retry of Run 2): A still traces back to Run 1, B reused from Run 2, C succeeds!
	prev2, err := a.previewRetry(run2ID)
	if err != nil {
		t.Fatalf("previewRetry on run2 failed: %v", err)
	}
	if prev2.ReuseCount != 2 || prev2.RerunCount != 1 {
		t.Fatalf("expected 2 reused + 1 rerun, got %+v", prev2)
	}
	if prev2.Steps[0].ReceiptRunID != run1ID || prev2.Steps[1].ReceiptRunID != run2ID {
		t.Fatalf("unexpected receipt provenance in prev2: s1=%+v s2=%+v", prev2.Steps[0], prev2.Steps[1])
	}
	run3ID := id()
	if _, err := a.retryFailed(run2ID, run3ID, prev2.Fingerprint); err != nil {
		t.Fatal(err)
	}
	run3 := waitRunDone(t, a, run3ID, 15*time.Second)
	if run3.State != "success" || run3.RetryOf != run2ID {
		t.Fatalf("unexpected run3: state=%s retryOf=%s", run3.State, run3.RetryOf)
	}
	if run3.Results["s1"].ReusedFrom != run1ID || run3.Results["s1"].ExecID != run1.Results["s1"].ExecID || run3.Results["s1"].Workdir != realProj {
		t.Fatalf("run3 s1 provenance/workdir mismatch: %+v", run3.Results["s1"])
	}
	if run3.Results["s2"].ReusedFrom != run2ID || run3.Results["s2"].ExecID != run2.Results["s2"].ExecID || run3.Results["s2"].Workdir != realProj {
		t.Fatalf("run3 s2 provenance/workdir mismatch: %+v", run3.Results["s2"])
	}
	if run3.Results["s3"].ReusedFrom != "" || run3.Results["s3"].ExecID == "" || run3.Results["s3"].ExecID == run2.Results["s3"].ExecID || run3.Results["s3"].Workdir != realProj {
		t.Fatalf("run3 s3 fresh exec/workdir mismatch: %+v", run3.Results["s3"])
	}
	if run3.ProjectPaths["chain-ro"] != realProj {
		t.Fatalf("run3 lost ProjectPaths: %+v", run3.ProjectPaths)
	}

	// Exact CLI call order across all 3 runs: A, B, B, C, C.
	calls := readRetryCalls(t, traceDir)
	gotKeys := make([]string, len(calls))
	for i, c := range calls {
		gotKeys[i] = c.Key
	}
	wantKeys := []string{"RETRY_STEP_A", "RETRY_STEP_B", "RETRY_STEP_B", "RETRY_STEP_C_FAIL_ONCE", "RETRY_STEP_C_FAIL_ONCE"}
	if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("unexpected CLI call sequence: got %v, want %v", gotKeys, wantKeys)
	}

	// Both Run 1 and Run 2 remain completely immutable.
	var r1Check, r2Check Run
	if !a.load("runs", run1ID, &r1Check) || !a.load("runs", run2ID, &r2Check) {
		t.Fatal("previous runs missing")
	}
	r1Now, _ := json.Marshal(r1Check)
	r2Now, _ := json.Marshal(r2Check)
	if !bytes.Equal(run1Snap, r1Now) || !bytes.Equal(run2Snap, r2Now) {
		t.Fatal("earlier runs mutated during repeated retries")
	}
}

