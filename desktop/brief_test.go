package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunBriefOutcomesAndUnknownStatuses(t *testing.T) {
	// 1. Completed 2/2
	b, text := buildRunBrief(Run{
		ID:    id(),
		Title: "本机健康检查",
		State: "success",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health"}, {Name: "s2", Node: "local", Action: "health"}},
		Results: map[string]Result{
			"s1": {State: "success", Output: "ok1"},
			"s2": {State: "success", Output: "ok2"},
		},
	}, false)
	if b.State != "success" || b.Label != "已完成" || b.DoneSteps != 2 || b.TotalSteps != 2 || b.FirstIssueStep != 0 {
		t.Fatalf("unexpected success brief: %+v", b)
	}
	if !strings.Contains(text, "已完成") || !strings.Contains(text, "2/2 步成功") {
		t.Fatalf("unexpected success brief text: %q", text)
	}

	// 2. Failed with timeout on step 2 and blocked on step 3
	b, text = buildRunBrief(Run{
		ID:    id(),
		Title: "三步检查",
		State: "failed",
		Steps: []Step{
			{Name: "s1", Node: "local", Action: "health"},
			{Name: "s2", Node: "local", Action: "ask", Agent: "claude", Prompt: "secret"},
			{Name: "s3", Node: "local", Action: "ask", Agent: "claude", Prompt: "after", After: []string{"s2"}},
		},
		Results: map[string]Result{
			"s1": {State: "success", Output: "ok"},
			"s2": {State: "timeout", Output: "deadline exceeded"},
			"s3": {State: "blocked"},
		},
	}, false)
	if b.State != "failed" || b.Label != "失败" || b.DoneSteps != 1 || b.TotalSteps != 3 || b.FirstIssueStep != 2 || b.FirstIssueState != "timeout" || b.FirstIssueLabel != "超时" {
		t.Fatalf("unexpected failed brief: %+v", b)
	}
	if !strings.Contains(text, "1/3 步成功") || !strings.Contains(text, "首个异常：第 2 步（超时）") {
		t.Fatalf("unexpected failed brief text: %q", text)
	}

	// 3. Cancelled / stopped
	b, text = buildRunBrief(Run{
		ID:    id(),
		Title: "长任务",
		State: "cancelled",
		Steps: []Step{{Name: "s1"}, {Name: "s2"}},
		Results: map[string]Result{
			"s1": {State: "success"},
			"s2": {State: "cancelled"},
		},
	}, false)
	if b.State != "cancelled" || b.Label != "已取消" || b.DoneSteps != 1 || b.TotalSteps != 2 {
		t.Fatalf("unexpected cancelled brief: %+v", b)
	}
	if !strings.Contains(text, "已取消") || !strings.Contains(text, "1/2 步成功") {
		t.Fatalf("unexpected cancelled brief text: %q", text)
	}

	// 4. Genuinely uncertain outcome is distinguished from failure
	b, text = buildRunBrief(Run{
		ID:    id(),
		Title: "远端核对",
		State: "uncertain",
		Steps: []Step{{Name: "s1"}, {Name: "s2"}},
		Results: map[string]Result{
			"s1": {State: "success"},
			"s2": {State: "uncertain"},
		},
	}, false)
	if b.State != "uncertain" || b.Label != "结果待核对" || b.FirstIssueStep != 2 || b.FirstIssueLabel != "待核对" {
		t.Fatalf("unexpected uncertain brief: %+v", b)
	}
	if strings.Contains(text, "失败") || strings.Contains(text, "已完成") || !strings.Contains(text, "结果待核对") {
		t.Fatalf("uncertain brief misclassified outcome: %q", text)
	}

	// 5. Unknown/unrecognized step & run statuses map deterministically to uncertain (never failed/success, never echoed raw)
	if st := status(map[string]Result{"a": {State: "weird_status_xyz"}, "b": {State: "queued"}}); st != "uncertain" {
		t.Fatalf("status() with unknown + queued = %q, want uncertain", st)
	}
	if st := status(map[string]Result{"a": {State: "failed"}, "b": {State: "weird_status_xyz"}}); st != "uncertain" {
		t.Fatalf("status() with failed + unknown = %q, want uncertain", st)
	}
	b, text = buildRunBrief(Run{
		ID:    id(),
		Title: "未知状态测试",
		State: "mystery_run_state",
		Steps: []Step{{Name: "s1"}, {Name: "s2"}},
		Results: map[string]Result{
			"s1": {State: "success"},
			"s2": {State: "mystery_step_state"},
		},
	}, false)
	if b.State != "uncertain" || b.Label != "结果待核对" || b.FirstIssueStep != 2 || b.FirstIssueState != "unknown" || b.FirstIssueLabel != "状态未知" {
		t.Fatalf("unexpected unknown status brief: %+v", b)
	}
	if strings.Contains(text, "mystery_run_state") || strings.Contains(text, "mystery_step_state") || strings.Contains(text, "失败") || strings.Contains(text, "已完成") {
		t.Fatalf("unknown status brief leaked raw status or misclassified: %q", text)
	}

	// 6. Contradictory success run state with non-success step is truthfully corrected
	b, _ = buildRunBrief(Run{
		ID:    id(),
		Title: "状态校对",
		State: "success",
		Steps: []Step{{Name: "s1"}, {Name: "s2"}},
		Results: map[string]Result{
			"s1": {State: "success"},
			"s2": {State: "failed"},
		},
	}, false)
	if b.State != "failed" || b.FirstIssueStep != 2 {
		t.Fatalf("expected truthful correction to failed, got %+v", b)
	}
}

func TestRunBriefDeduplicationAndRestart(t *testing.T) {
	dir := t.TempDir()
	a, err := openApp(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Run finishes -> emits 1 brief with exact RunID.
	runID, err := a.start(Run{
		ID:    id(),
		Title: "单次检查",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()

	msgs := entries[Entry](a, "messages")
	if len(msgs) != 1 || msgs[0].Role != "event" || msgs[0].RunID != runID || msgs[0].Brief == nil {
		t.Fatalf("expected 1 structured event brief, got %+v", msgs)
	}

	// 2. Duplicate terminal notification for the same run & state -> suppressed.
	var r Run
	a.load("runs", runID, &r)
	if emitted, err := a.recordRunBrief(&r); err != nil || emitted {
		t.Fatalf("duplicate terminal notification was not deduplicated: emitted=%v err=%v", emitted, err)
	}
	if got := len(entries[Entry](a, "messages")); got != 1 {
		t.Fatalf("expected 1 message after duplicate notification, got %d", got)
	}

	// 3. Interrupted running run recovers on restart -> emits 1 uncertain brief, and 0 on second restart.
	interruptedID := id()
	interrupted := Run{
		ID:    interruptedID,
		Title: "中断任务",
		State: "running",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health"}, {Name: "s2", Node: "local", Action: "health"}},
		Results: map[string]Result{
			"s1": {State: "success"},
			"s2": {State: "running"},
		},
	}
	if err := a.save("runs", interruptedID, interrupted); err != nil {
		t.Fatal(err)
	}
	a.close()

	// Reopen #1: interrupted run transitions running -> uncertain and emits 1 brief; already-terminal run does not re-emit.
	a, err = openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	msgs = entries[Entry](a, "messages")
	if len(msgs) != 2 {
		t.Fatalf("expected 2 briefs after restart recovery, got %d: %+v", len(msgs), msgs)
	}
	if msgs[1].RunID != interruptedID || msgs[1].Brief == nil || msgs[1].Brief.State != "uncertain" {
		t.Fatalf("unexpected restart recovery brief: %+v", msgs[1])
	}

	// Reopen #2: no new briefs emitted on subsequent restart.
	a.close()
	a, err = openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if got := len(entries[Entry](a, "messages")); got != 2 {
		t.Fatalf("expected 2 briefs after second restart, got %d", got)
	}

	// 4. Real terminal transition after resume (uncertain -> success) emits once, and duplicate success does not.
	var resumed Run
	a.load("runs", interruptedID, &resumed)
	resumed.State = "success"
	resumed.Results["s2"] = Result{State: "success"}
	a.persist(&resumed)
	if emitted, err := a.recordRunBrief(&resumed); err != nil || !emitted {
		t.Fatalf("expected real terminal transition uncertain->success to emit brief: emitted=%v err=%v", emitted, err)
	}
	if emitted, err := a.recordRunBrief(&resumed); err != nil || emitted {
		t.Fatalf("expected duplicate post-resume success to be suppressed: emitted=%v err=%v", emitted, err)
	}
	msgs = entries[Entry](a, "messages")
	if len(msgs) != 3 || msgs[2].Brief.State != "success" || msgs[2].RunID != interruptedID {
		t.Fatalf("unexpected briefs after real transition: %+v", msgs)
	}
}

func TestScheduledBriefDeduplicationAndRecovery(t *testing.T) {
	dir := t.TempDir()
	a, err := openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	steps := []Step{{Name: "s1", Node: "local", Action: "health"}, {Name: "s2", Node: "local", Action: "health"}}
	loopA := id()
	loopB := id()
	loopC := id()

	recordRound := func(app *App, loopID, title, state string, results map[string]Result) (string, bool) {
		t.Helper()
		r := Run{
			ID:      id(),
			Title:   title,
			State:   state,
			Steps:   steps,
			Results: results,
			LoopID:  loopID,
		}
		if err := app.save("runs", r.ID, r); err != nil {
			t.Fatal(err)
		}
		emitted, err := app.recordRunBrief(&r)
		if err != nil {
			t.Fatal(err)
		}
		return r.ID, emitted
	}

	okRes := map[string]Result{"s1": {State: "success"}, "s2": {State: "success"}}
	failRes := map[string]Result{"s1": {State: "success"}, "s2": {State: "failed"}}

	// Loop A Round 1 success -> emits once.
	runA1, emitted := recordRound(a, loopA, "定时巡检 · 第 1/5 轮", "success", okRes)
	if !emitted {
		t.Fatal("expected first scheduled success for loopA to emit")
	}
	// Loop B with IDENTICAL title and steps completes Round 1 -> MUST also emit (no cross-schedule suppression).
	runB1, emitted := recordRound(a, loopB, "定时巡检 · 第 1/5 轮", "success", okRes)
	if !emitted {
		t.Fatal("expected first scheduled success for distinct loopB with identical title/steps to emit")
	}
	// Loop A Round 2 & 3 identical success -> suppressed within loopA.
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 2/5 轮", "success", okRes); emitted {
		t.Fatal("expected second identical scheduled success within loopA to be suppressed")
	}
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 3/5 轮", "success", okRes); emitted {
		t.Fatal("expected third identical scheduled success within loopA to be suppressed")
	}
	// Loop A Round 4 failure -> surfaces once.
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 4/5 轮", "failed", failRes); !emitted {
		t.Fatal("expected scheduled failure for loopA to surface")
	}
	// Loop C (new schedule instance with identical title and steps) completes Round 1 -> emits normally and MUST NOT be marked recovered.
	runC1, emitted := recordRound(a, loopC, "定时巡检 · 第 1/5 轮", "success", okRes)
	if !emitted {
		t.Fatal("expected first scheduled success for distinct loopC to emit")
	}
	// Loop A Round 5 identical failure -> suppressed within loopA.
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 5/5 轮", "failed", failRes); emitted {
		t.Fatal("expected repeated identical scheduled failure within loopA to be suppressed")
	}
	// Loop A Round 6 recovery -> surfaces once with Recovered=true.
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 6/7 轮", "success", okRes); !emitted {
		t.Fatal("expected scheduled recovery for loopA to surface")
	}
	// Loop A Round 7 identical post-recovery success -> suppressed.
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 7/7 轮", "success", okRes); emitted {
		t.Fatal("expected post-recovery identical success within loopA to be suppressed")
	}

	// Restart persists per-LoopID brief state -> Loop A & Loop B identical success still suppressed, zero duplicates.
	a.close()
	a, err = openApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if _, emitted := recordRound(a, loopA, "定时巡检 · 第 8/8 轮", "success", okRes); emitted {
		t.Fatal("expected identical success for loopA after restart to remain suppressed")
	}
	if _, emitted := recordRound(a, loopB, "定时巡检 · 第 2/5 轮", "success", okRes); emitted {
		t.Fatal("expected identical success for loopB after restart to remain suppressed")
	}

	msgs := entries[Entry](a, "messages")
	if len(msgs) != 5 {
		t.Fatalf("expected exactly 5 briefs (loopA ok, loopB ok, loopA fail, loopC ok, loopA recovery), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].RunID != runA1 || msgs[0].Brief.State != "success" || msgs[0].Brief.Recovered {
		t.Fatalf("unexpected brief[0] (loopA ok): %+v", msgs[0].Brief)
	}
	if msgs[1].RunID != runB1 || msgs[1].Brief.State != "success" || msgs[1].Brief.Recovered {
		t.Fatalf("unexpected brief[1] (loopB ok): %+v", msgs[1].Brief)
	}
	if msgs[2].Brief.State != "failed" || msgs[2].Brief.FirstIssueStep != 2 || msgs[2].Brief.FirstIssueLabel != "失败" {
		t.Fatalf("unexpected brief[2] (loopA fail): %+v", msgs[2].Brief)
	}
	if msgs[3].RunID != runC1 || msgs[3].Brief.State != "success" || msgs[3].Brief.Recovered || strings.Contains(msgs[3].Text, "已恢复") {
		t.Fatalf("distinct loopC must never be marked recovered: %+v text=%q", msgs[3].Brief, msgs[3].Text)
	}
	if msgs[4].Brief.State != "success" || !msgs[4].Brief.Recovered || !strings.Contains(msgs[4].Text, "已恢复") {
		t.Fatalf("unexpected brief[4] (loopA recovery): %+v text=%q", msgs[4].Brief, msgs[4].Text)
	}
}

func TestRunBriefAvoidsAutoDerivedPromptTitles(t *testing.T) {
	a := testApp(t)
	const secretPrompt = "PRIVATE_PROMPT_SECRET_4491 check production credentials"
	derivedPrefix := cut(secretPrompt, 34)

	// 1. Direct run whose Title was auto-derived from the first ask prompt.
	runID := id()
	r := Run{
		ID:    runID,
		Title: derivedPrefix,
		State: "success",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Prompt: secretPrompt}},
		Results: map[string]Result{
			"s1": {State: "success", Output: "ok"},
		},
	}
	if err := a.save("runs", r.ID, r); err != nil {
		t.Fatal(err)
	}
	emitted, err := a.recordRunBrief(&r)
	if err != nil || !emitted {
		t.Fatalf("expected brief to emit: emitted=%v err=%v", emitted, err)
	}

	// 2. Loop run whose Title has a prompt-derived prefix + round suffix.
	loopRunID := id()
	lr := Run{
		ID:     loopRunID,
		LoopID: id(),
		Title:  derivedPrefix + " · 第 1/2 轮",
		State:  "failed",
		Steps:  []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Prompt: secretPrompt}},
		Results: map[string]Result{
			"s1": {State: "failed", Output: "PRIVATE_OUTPUT_9911"},
		},
	}
	if err := a.save("runs", lr.ID, lr); err != nil {
		t.Fatal(err)
	}
	emitted, err = a.recordRunBrief(&lr)
	if err != nil || !emitted {
		t.Fatalf("expected loop brief to emit: emitted=%v err=%v", emitted, err)
	}

	msgs := entries[Entry](a, "messages")
	if len(msgs) != 2 {
		t.Fatalf("expected 2 briefs, got %d", len(msgs))
	}
	for i, m := range msgs {
		raw, _ := json.Marshal(m)
		if strings.Contains(string(raw), "PRIVATE_PROMPT_SECRET_4491") || strings.Contains(string(raw), "PRIVATE_OUTPUT_9911") {
			t.Fatalf("brief[%d] leaked auto-derived prompt title or output: %s", i, string(raw))
		}
	}
	if msgs[0].RunID != runID || msgs[0].Brief.RunID != runID || msgs[0].Brief.Title != "Agent 任务" {
		t.Fatalf("unexpected sanitized direct brief: %+v", msgs[0].Brief)
	}
	if msgs[1].RunID != loopRunID || msgs[1].Brief.RunID != loopRunID || msgs[1].Brief.Title != "循环任务 · 第 1/2 轮" {
		t.Fatalf("unexpected sanitized loop brief: %+v", msgs[1].Brief)
	}

	// Outbound ShareStatus summary and /任务 chat shortcut must also avoid repeating prompt-derived titles.
	sum := summary(a)
	if strings.Contains(sum, "PRIVATE_PROMPT_SECRET_4491") {
		t.Fatalf("summary() leaked prompt-derived run title: %q", sum)
	}
	if taskReply, ok := a.direct("/任务"); !ok || strings.Contains(taskReply, "PRIVATE_PROMPT_SECRET_4491") {
		t.Fatalf("/任务 direct command leaked prompt-derived run title (ok=%v): %q", ok, taskReply)
	}
}

func TestRunBriefPrivacyAndLocalOnly(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux fake agent script")
	}
	a := testApp(t)

	var apiHits atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.WriteHeader(500)
	}))
	defer stub.Close()

	s := a.settings()
	s.Chat = "api"
	s.Base = stub.URL
	s.Model = "sim-model"
	s.Recall = true
	s.ShareStatus = true
	if err := a.configure(s, "", false); err != nil {
		t.Fatal(err)
	}

	const marker = "SYNTHETIC_PRIVACY_MARKER_948271"
	const secretPath = "/home/user/.ssh/id_secret_key"
	const secretConn = "ops@10.99.88.77"
	const secretPrompt = "inspect " + marker + " at " + secretPath + " via " + secretConn

	root := t.TempDir()
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	fakeClaude := "#!/usr/bin/env python3\nimport json\nprint(json.dumps({'result': 'OUT " + marker + " " + secretPath + " " + secretConn + "'}))\n"
	if err := os.WriteFile(filepath.Join(root, "claude"), []byte(fakeClaude), 0700); err != nil {
		t.Fatal(err)
	}

	runID, err := a.start(Run{
		ID:    id(),
		Title: "隐私边界测试",
		Steps: []Step{{
			Name:    "s1",
			Node:    "local",
			Agent:   "claude",
			Action:  "ask",
			Project: "desk",
			Prompt:  secretPrompt,
			Timeout: 10,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()

	if apiHits.Load() != 0 {
		t.Fatalf("run briefing triggered external model API (%d hits)", apiHits.Load())
	}

	// Verify run record still keeps full output on demand for details page.
	var stored Run
	if !a.load("runs", runID, &stored) || !strings.Contains(stored.Results["s1"].Output, marker) {
		t.Fatalf("expected run details to retain raw output on demand, got %+v", stored)
	}

	// Verify brief entry and serialized JSON never leak marker, prompt, output, path, connection info, or proposal block.
	msgs := entries[Entry](a, "messages")
	if len(msgs) != 1 {
		t.Fatalf("expected 1 brief message, got %d", len(msgs))
	}
	rawMsg, _ := json.Marshal(msgs[0])
	for _, forbidden := range []string{marker, secretPath, secretConn, secretPrompt, "```fleet"} {
		if strings.Contains(string(rawMsg), forbidden) {
			t.Fatalf("brief leaked forbidden content %q: %s", forbidden, string(rawMsg))
		}
	}

	// Verify outbound chat context never includes the synthetic marker even with Recall=true & ShareStatus=true.
	turns := a.context(a.settings(), "查看隐私边界测试结果")
	rawCtx, _ := json.Marshal(turns)
	for _, forbidden := range []string{marker, secretPath, secretConn} {
		if strings.Contains(string(rawCtx), forbidden) {
			t.Fatalf("outbound chat context leaked forbidden content %q: %s", forbidden, string(rawCtx))
		}
	}
}
