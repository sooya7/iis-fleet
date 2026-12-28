package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProgressFixtureHelper acts as a synthetic local CLI executable on both
// Linux and Windows when FLEET_PROGRESS_FIXTURE=1 is set.
func TestProgressFixtureHelper(t *testing.T) {
	if os.Getenv("FLEET_PROGRESS_FIXTURE") != "1" {
		return
	}
	dir := os.Getenv("FLEET_PROGRESS_DIR")
	raw, _ := io.ReadAll(os.Stdin)
	fields := strings.Fields(string(raw))
	key := ""
	if len(fields) > 0 {
		key = fields[0]
	}
	if dir == "" || key == "" {
		os.Exit(2)
	}
	touch := func(name string) {
		_ = os.WriteFile(filepath.Join(dir, name), []byte("ok"), 0600)
	}
	waitFile := func(name string, timeout time.Duration) bool {
		deadline := time.Now().Add(timeout)
		target := filepath.Join(dir, name)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(target); err == nil {
				return true
			}
			time.Sleep(15 * time.Millisecond)
		}
		return false
	}

	touch(key + ".started")
	switch {
	case strings.HasPrefix(key, "PHASED"):
		if !waitFile(key+".emit", 10*time.Second) {
			os.Exit(3)
		}
		_, _ = os.Stderr.WriteString("harmless progress stderr SECRET_STDERR_LEAK_888\n")
		_ = os.Stderr.Sync()
		touch(key + ".emitted")
		if !waitFile(key+".finish", 10*time.Second) {
			os.Exit(4)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "final-phased-reply"})
		os.Exit(0)

	case strings.HasPrefix(key, "QUIET"):
		if !waitFile(key+".finish", 10*time.Second) {
			os.Exit(5)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "final-quiet-reply"})
		os.Exit(0)

	case strings.HasPrefix(key, "EMIT_TWICE"):
		if !waitFile(key+".emit1", 10*time.Second) {
			os.Exit(6)
		}
		_, _ = os.Stderr.WriteString("step activity chunk 1\n")
		_ = os.Stderr.Sync()
		touch(key + ".emitted1")
		if !waitFile(key+".emit2", 10*time.Second) {
			os.Exit(7)
		}
		_, _ = os.Stderr.WriteString("step activity chunk 2\n")
		_ = os.Stderr.Sync()
		touch(key + ".emitted2")
		if !waitFile(key+".finish", 10*time.Second) {
			os.Exit(8)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "final-twice-reply"})
		os.Exit(0)

	case strings.HasPrefix(key, "CANCEL"):
		time.Sleep(30 * time.Second)
		os.Exit(0)

	case strings.HasPrefix(key, "EDIT_HOLD"):
		if !waitFile(key+".finish", 10*time.Second) {
			os.Exit(9)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "edit-done"})
		os.Exit(0)
	}
	os.Exit(1)
}

func setupProgressFixture(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeProgressStub(binDir, "claude", exe); err != nil {
		t.Fatal(err)
	}
	sigDir := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEET_PROGRESS_DIR", sigDir)
	return sigDir
}

func waitForSignalFile(t *testing.T, dir, name string, timeout time.Duration) {
	t.Helper()
	target := filepath.Join(dir, name)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(target); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for signal file %s", name)
}

func writeSignalFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
}

func waitForCondition(t *testing.T, desc string, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestLocalProgressPhasedLifecycleAndNoLeakage(t *testing.T) {
	a := testApp(t)
	sigDir := setupProgressFixture(t)

	runID := id()
	if _, err := a.start(Run{
		ID:    runID,
		Title: "phased-progress",
		Steps: []Step{{
			Name:    "s1",
			Node:    "local",
			Agent:   "claude",
			Action:  "ask",
			Project: "desk",
			Prompt:  "PHASED_1 SECRET_PROMPT_TOKEN_777",
			Timeout: 30,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	waitForSignalFile(t, sigDir, "PHASED_1.started", 5*time.Second)

	// 1. Before output: StartedAt > 0, no output events yet.
	snap := a.progressSnapshot()
	p, ok := snap[runID]
	if !ok {
		t.Fatalf("expected active progress entry for %s", runID)
	}
	if p.Step != "s1" || p.Node != "local" || p.Agent != "claude" || p.StartedAt <= 0 {
		t.Fatalf("unexpected initial progress: %+v", p)
	}
	if p.OutputEvents != 0 || p.LastOutputAt != 0 {
		t.Fatalf("expected zero output activity before subprocess writes, got %+v", p)
	}

	// 2. Trigger harmless output on stderr -> progress updates with real activity count & timestamp.
	writeSignalFile(t, sigDir, "PHASED_1.emit")
	waitForSignalFile(t, sigDir, "PHASED_1.emitted", 5*time.Second)
	waitForCondition(t, "output activity recorded", 3*time.Second, func() bool {
		cur, exists := a.progressSnapshot()[runID]
		return exists && cur.OutputEvents > 0 && cur.LastOutputAt >= cur.StartedAt
	})

	// 3. Verify /api/activity, /api/state progress, chat messages, and summary(a) do not leak raw stderr/prompt/paths.
	act, err := a.api(context.Background(), "activity", input{})
	if err != nil {
		t.Fatal(err)
	}
	actMap := act.(M)
	progJSON, _ := json.Marshal(actMap["progress"])
	stateJSON, _ := json.Marshal(a.state()["progress"])
	sumText := summary(a)
	for _, forbidden := range []string{"SECRET_STDERR_LEAK_888", "SECRET_PROMPT_TOKEN_777", sigDir} {
		if strings.Contains(string(progJSON), forbidden) {
			t.Fatalf("activity progress leaked %q: %s", forbidden, string(progJSON))
		}
		if strings.Contains(string(stateJSON), forbidden) {
			t.Fatalf("state progress leaked %q: %s", forbidden, string(stateJSON))
		}
		if strings.Contains(sumText, forbidden) {
			t.Fatalf("summary leaked %q: %s", forbidden, sumText)
		}
	}
	if len(entries[Entry](a, "messages")) != 0 {
		t.Fatalf("expected no chat/notification messages while running, got %+v", entries[Entry](a, "messages"))
	}

	// 4. Finish task -> progress cleared, normal stdout reply & final receipt preserved.
	writeSignalFile(t, sigDir, "PHASED_1.finish")
	a.wg.Wait()

	if _, still := a.progressSnapshot()[runID]; still {
		t.Fatalf("expected progress to be cleared after completion, got %+v", a.progressSnapshot())
	}
	var r Run
	if !a.load("runs", runID, &r) {
		t.Fatal("missing run record")
	}
	if r.State != "success" || r.Results["s1"].State != "success" || r.Results["s1"].Output != "final-phased-reply" {
		t.Fatalf("unexpected final run receipt: state=%q step=%+v", r.State, r.Results["s1"])
	}
	msgs := entries[Entry](a, "messages")
	if len(msgs) != 1 || strings.Contains(msgs[0].Text, "SECRET_STDERR_LEAK_888") {
		t.Fatalf("unexpected completion event message: %+v", msgs)
	}
}

func TestLocalProgressQuietTaskHasNoFakeActivity(t *testing.T) {
	a := testApp(t)
	sigDir := setupProgressFixture(t)

	runID := id()
	if _, err := a.start(Run{
		ID:    runID,
		Title: "quiet-task",
		Steps: []Step{{
			Name:    "s1",
			Node:    "local",
			Agent:   "claude",
			Action:  "ask",
			Project: "desk",
			Prompt:  "QUIET_1",
			Timeout: 30,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	waitForSignalFile(t, sigDir, "QUIET_1.started", 5*time.Second)
	time.Sleep(250 * time.Millisecond)

	p, ok := a.progressSnapshot()[runID]
	if !ok {
		t.Fatal("expected quiet task to remain in active progress")
	}
	if p.StartedAt <= 0 || p.OutputEvents != 0 || p.LastOutputAt != 0 {
		t.Fatalf("quiet task should have zero fake output activity, got %+v", p)
	}
	var running Run
	a.load("runs", runID, &running)
	if running.State != "running" || running.Results["s1"].State != "running" {
		t.Fatalf("quiet task should remain running without stuck error, got %+v", running)
	}

	writeSignalFile(t, sigDir, "QUIET_1.finish")
	a.wg.Wait()

	if _, still := a.progressSnapshot()[runID]; still {
		t.Fatal("expected quiet task progress cleared on completion")
	}
	var done Run
	a.load("runs", runID, &done)
	if done.State != "success" || done.Results["s1"].Output != "final-quiet-reply" {
		t.Fatalf("unexpected quiet task completion: %+v", done)
	}
}

func TestLocalProgressTwoTaskIsolationAndCancel(t *testing.T) {
	a := testApp(t)
	sigDir := setupProgressFixture(t)

	runA := id()
	runB := id()
	if _, err := a.start(Run{
		ID:    runA,
		Title: "task-a-active",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "desk", Prompt: "EMIT_TWICE_A", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.start(Run{
		ID:    runB,
		Title: "task-b-quiet",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "desk", Prompt: "QUIET_B", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}

	waitForSignalFile(t, sigDir, "EMIT_TWICE_A.started", 5*time.Second)
	waitForSignalFile(t, sigDir, "QUIET_B.started", 5*time.Second)

	// Emit twice on Task A only.
	writeSignalFile(t, sigDir, "EMIT_TWICE_A.emit1")
	waitForSignalFile(t, sigDir, "EMIT_TWICE_A.emitted1", 5*time.Second)
	writeSignalFile(t, sigDir, "EMIT_TWICE_A.emit2")
	waitForSignalFile(t, sigDir, "EMIT_TWICE_A.emitted2", 5*time.Second)

	waitForCondition(t, "Task A output count >= 2", 3*time.Second, func() bool {
		snap := a.progressSnapshot()
		return snap[runA].OutputEvents >= 2
	})

	snap := a.progressSnapshot()
	if snap[runA].OutputEvents < 2 || snap[runA].LastOutputAt == 0 {
		t.Fatalf("expected Task A to record >=2 output events, got %+v", snap[runA])
	}
	if snap[runB].StartedAt == 0 || snap[runB].OutputEvents != 0 || snap[runB].LastOutputAt != 0 {
		t.Fatalf("expected Task B to stay isolated with 0 output events, got %+v", snap[runB])
	}

	// Cancel Task B -> Task B clears progress and becomes cancelled while Task A keeps running untouched.
	if _, err := a.api(context.Background(), "control", input{ID: runB, Op: "cancel"}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, "Task B cancelled and cleared", 5*time.Second, func() bool {
		var rb Run
		a.load("runs", runB, &rb)
		_, stillB := a.progressSnapshot()[runB]
		return rb.State == "cancelled" && !stillB
	})

	snapAfterCancel := a.progressSnapshot()
	if snapAfterCancel[runA].OutputEvents < 2 {
		t.Fatalf("cancelling Task B affected Task A progress: %+v", snapAfterCancel[runA])
	}

	// Finish Task A.
	writeSignalFile(t, sigDir, "EMIT_TWICE_A.finish")
	a.wg.Wait()

	if len(a.progressSnapshot()) != 0 {
		t.Fatalf("expected empty progress map after both tasks finish, got %+v", a.progressSnapshot())
	}
	var ra, rb Run
	a.load("runs", runA, &ra)
	a.load("runs", runB, &rb)
	if ra.State != "success" || ra.Results["s1"].Output != "final-twice-reply" {
		t.Fatalf("unexpected Task A final state: %+v", ra)
	}
	if rb.State != "cancelled" || rb.Results["s1"].State != "cancelled" {
		t.Fatalf("unexpected Task B final state: %+v", rb)
	}
}

func TestLocalProgressCancelClearsRunningState(t *testing.T) {
	a := testApp(t)
	sigDir := setupProgressFixture(t)

	runID := id()
	if _, err := a.start(Run{
		ID:    runID,
		Title: "cancel-progress",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "desk", Prompt: "CANCEL_1", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}

	waitForSignalFile(t, sigDir, "CANCEL_1.started", 5*time.Second)
	if _, ok := a.progressSnapshot()[runID]; !ok {
		t.Fatal("expected running task in progress snapshot")
	}

	if _, err := a.api(context.Background(), "control", input{ID: runID, Op: "cancel"}); err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()

	if _, still := a.progressSnapshot()[runID]; still {
		t.Fatalf("cancelled task still present in progress snapshot: %+v", a.progressSnapshot())
	}
	var r Run
	a.load("runs", runID, &r)
	if r.State != "cancelled" || r.Results["s1"].State != "cancelled" {
		t.Fatalf("expected cancelled state, got run=%q step=%q", r.State, r.Results["s1"].State)
	}
}

func TestLocalEditLockStillSerializesSameProject(t *testing.T) {
	a := testApp(t)
	sigDir := setupProgressFixture(t)
	workDir := t.TempDir()
	if err := a.project(Project{Name: "editable-work", Path: workDir, Edit: true}, false); err != nil {
		t.Fatal(err)
	}

	run1 := id()
	if _, err := a.start(Run{
		ID:    run1,
		Title: "edit-1",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "editable-work", Mode: "edit", Prompt: "EDIT_HOLD_1", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	waitForSignalFile(t, sigDir, "EDIT_HOLD_1.started", 5*time.Second)

	run2 := id()
	if _, err := a.start(Run{
		ID:    run2,
		Title: "edit-2",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "editable-work", Mode: "edit", Prompt: "EDIT_HOLD_2", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}

	waitForCondition(t, "second edit task rejected while first holds directory lock", 5*time.Second, func() bool {
		var r2 Run
		a.load("runs", run2, &r2)
		return r2.State == "failed"
	})

	var r2 Run
	a.load("runs", run2, &r2)
	if !strings.Contains(r2.Results["s1"].Output, "正忙") {
		t.Fatalf("expected busy directory error for concurrent edit, got %+v", r2.Results["s1"])
	}

	writeSignalFile(t, sigDir, "EDIT_HOLD_1.finish")
	a.wg.Wait()

	var r1 Run
	a.load("runs", run1, &r1)
	if r1.State != "success" || r1.Results["s1"].Output != "edit-done" {
		t.Fatalf("expected first edit task to succeed, got %+v", r1)
	}
}

func TestLocalLockSerializesOverlappingParentChildAndReaderWriter(t *testing.T) {
	a := testApp(t)
	sigDir := setupProgressFixture(t)

	parentDir := t.TempDir()
	childDir := filepath.Join(parentDir, "nested-child")
	if err := os.MkdirAll(childDir, 0700); err != nil {
		t.Fatal(err)
	}
	disjointDir := t.TempDir()

	for _, proj := range []Project{
		{Name: "parent-work", Path: parentDir, Edit: true},
		{Name: "child-work", Path: childDir, Edit: true},
		{Name: "disjoint-work", Path: disjointDir, Edit: true},
	} {
		if err := a.project(proj, false); err != nil {
			t.Fatal(err)
		}
	}

	expectBusyRejected := func(title, project, mode, prompt string) {
		t.Helper()
		rid := id()
		if _, err := a.start(Run{
			ID:    rid,
			Title: title,
			Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: project, Mode: mode, Prompt: prompt, Timeout: 30}},
		}); err != nil {
			t.Fatal(err)
		}
		waitForCondition(t, title+" rejected as busy", 5*time.Second, func() bool {
			var r Run
			a.load("runs", rid, &r)
			return r.State == "failed"
		})
		var r Run
		a.load("runs", rid, &r)
		if !strings.Contains(r.Results["s1"].Output, "正忙") {
			t.Fatalf("%s: expected busy error, got %+v", title, r.Results["s1"])
		}
	}

	// 1. Active writer on parent blocks: child writer, child reader, parent reader.
	// Disjoint writer runs concurrently with isolated live progress.
	parentEdit := id()
	if _, err := a.start(Run{
		ID:    parentEdit,
		Title: "parent-edit",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "parent-work", Mode: "edit", Prompt: "EDIT_HOLD_PARENT", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	waitForSignalFile(t, sigDir, "EDIT_HOLD_PARENT.started", 5*time.Second)

	expectBusyRejected("child-edit-vs-parent-edit", "child-work", "edit", "EDIT_HOLD_CHILD_1")
	expectBusyRejected("child-read-vs-parent-edit", "child-work", "plan", "QUIET_CHILD_READ")
	expectBusyRejected("parent-read-vs-parent-edit", "parent-work", "plan", "QUIET_PARENT_READ")

	disjointEdit := id()
	if _, err := a.start(Run{
		ID:    disjointEdit,
		Title: "disjoint-edit",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "disjoint-work", Mode: "edit", Prompt: "EDIT_HOLD_DISJOINT", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	waitForSignalFile(t, sigDir, "EDIT_HOLD_DISJOINT.started", 5*time.Second)
	snap := a.progressSnapshot()
	if _, ok := snap[parentEdit]; !ok {
		t.Fatal("expected parentEdit in live progress")
	}
	if _, ok := snap[disjointEdit]; !ok {
		t.Fatal("expected disjointEdit in live progress")
	}

	// Cancelling parentEdit releases its lock and clears progress while disjointEdit continues.
	if _, err := a.api(context.Background(), "control", input{ID: parentEdit, Op: "cancel"}); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, "parentEdit cancelled and cleared", 5*time.Second, func() bool {
		var r Run
		a.load("runs", parentEdit, &r)
		_, still := a.progressSnapshot()[parentEdit]
		return r.State == "cancelled" && !still
	})

	// 2. Active writer on child blocks parent writer and parent reader.
	childEdit := id()
	if _, err := a.start(Run{
		ID:    childEdit,
		Title: "child-edit",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "child-work", Mode: "edit", Prompt: "EDIT_HOLD_CHILD_2", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	waitForSignalFile(t, sigDir, "EDIT_HOLD_CHILD_2.started", 5*time.Second)

	expectBusyRejected("parent-edit-vs-child-edit", "parent-work", "edit", "EDIT_HOLD_PARENT_2")
	expectBusyRejected("parent-read-vs-child-edit", "parent-work", "plan", "QUIET_PARENT_READ_2")

	writeSignalFile(t, sigDir, "EDIT_HOLD_CHILD_2.finish")
	writeSignalFile(t, sigDir, "EDIT_HOLD_DISJOINT.finish")
	a.wg.Wait()

	// 3. Active reader on child blocks writer on parent and writer on child, while allowing another reader.
	childRead := id()
	if _, err := a.start(Run{
		ID:    childRead,
		Title: "child-read",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "child-work", Mode: "plan", Prompt: "QUIET_CHILD_HOLD", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	waitForSignalFile(t, sigDir, "QUIET_CHILD_HOLD.started", 5*time.Second)

	expectBusyRejected("parent-edit-vs-child-read", "parent-work", "edit", "EDIT_HOLD_PARENT_3")
	expectBusyRejected("child-edit-vs-child-read", "child-work", "edit", "EDIT_HOLD_CHILD_3")

	parentRead := id()
	if _, err := a.start(Run{
		ID:    parentRead,
		Title: "parent-read",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "parent-work", Mode: "plan", Prompt: "QUIET_PARENT_HOLD", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}
	waitForSignalFile(t, sigDir, "QUIET_PARENT_HOLD.started", 5*time.Second)

	writeSignalFile(t, sigDir, "QUIET_CHILD_HOLD.finish")
	writeSignalFile(t, sigDir, "QUIET_PARENT_HOLD.finish")
	a.wg.Wait()

	for _, tc := range []struct {
		id, want string
	}{
		{childEdit, "edit-done"},
		{disjointEdit, "edit-done"},
		{childRead, "final-quiet-reply"},
		{parentRead, "final-quiet-reply"},
	} {
		var r Run
		a.load("runs", tc.id, &r)
		if r.State != "success" || r.Results["s1"].Output != tc.want {
			t.Fatalf("run %s: expected success with %q, got %+v", tc.id, tc.want, r)
		}
	}
}
