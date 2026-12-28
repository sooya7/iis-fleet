package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestActiveWorkIdleAndCompletedRecords(t *testing.T) {
	a := testApp(t)

	if w := a.activeWork(); w.Active() {
		t.Fatalf("expected fresh app to be idle, got %+v", w)
	}

	// Completed runs, completed loops, and saved templates are not active runs.
	if err := a.save("runs", "done-run", Run{ID: "done-run", Title: "Done", State: "success"}); err != nil {
		t.Fatal(err)
	}
	if err := a.save("loops", "done-loop", Loop{ID: "done-loop", Title: "Done Loop", State: "success"}); err != nil {
		t.Fatal(err)
	}
	if err := a.save("templates", "tpl-1", Run{ID: "tpl-1", Title: "Template"}); err != nil {
		t.Fatal(err)
	}
	if w := a.activeWork(); w.Active() {
		t.Fatalf("expected completed records and templates to be idle, got %+v", w)
	}
}

func TestActiveWorkDetectsStreamingChat(t *testing.T) {
	a := testApp(t)
	started := make(chan struct{})
	release := make(chan struct{})
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case <-r.Context().Done():
		}
	}))
	defer stub.Close()

	s := a.settings()
	s.Chat = "api"
	s.Model = "sim"
	s.Base = stub.URL
	if err := a.configure(s, "", false); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		a.chatHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), "你好")
		close(done)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("chat stream did not start")
	}

	w := a.activeWork()
	if !w.Active() || !w.Chat || w.Jobs != 0 || w.Loops != 0 {
		t.Fatalf("expected active streaming chat, got %+v", w)
	}
	if !strings.Contains(w.confirmQuitPrompt(), "对话回复") {
		t.Fatalf("expected prompt to mention chat reply, got %q", w.confirmQuitPrompt())
	}

	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("chat stream did not finish")
	}

	if w := a.activeWork(); w.Active() {
		t.Fatalf("expected idle after chat finished, got %+v", w)
	}
}

func TestActiveWorkDistinguishesRunningAndIdleQueuedLoops(t *testing.T) {
	a := testApp(t)

	// Standalone running job worker.
	a.guard.Lock()
	a.workers["job-1"] = func() {}
	a.guard.Unlock()

	w := a.activeWork()
	if !w.Active() || w.Jobs != 1 || w.Loops != 0 || w.Chat {
		t.Fatalf("expected 1 active job, got %+v", w)
	}
	if !strings.Contains(w.confirmQuitPrompt(), "1 个运行中任务") {
		t.Fatalf("unexpected prompt: %q", w.confirmQuitPrompt())
	}

	// Remove standalone job, add an actively executing loop and its spawned worker run.
	a.guard.Lock()
	delete(a.workers, "job-1")
	a.workers["loop-run-1"] = func() {}
	a.loops["loop-1"] = func() {}
	a.guard.Unlock()
	if err := a.save("loops", "loop-1", Loop{ID: "loop-1", Title: "Check", State: "running", RunID: "loop-run-1"}); err != nil {
		t.Fatal(err)
	}

	w = a.activeWork()
	if !w.Active() || w.Loops != 1 || w.Jobs != 0 || w.Chat {
		t.Fatalf("expected 1 active loop without double-counting its worker, got %+v", w)
	}
	if !strings.Contains(w.confirmQuitPrompt(), "1 个执行中循环") {
		t.Fatalf("unexpected prompt: %q", w.confirmQuitPrompt())
	}

	// Transition loop to idle queued schedule waiting for its next interval (no active worker).
	a.guard.Lock()
	delete(a.workers, "loop-run-1")
	a.guard.Unlock()
	if err := a.save("loops", "loop-1", Loop{
		ID:    "loop-1",
		Title: "Check",
		State: "queued",
		RunID: "loop-run-1",
		Next:  now() + 600000,
	}); err != nil {
		t.Fatal(err)
	}

	if w := a.activeWork(); w.Active() {
		t.Fatalf("expected idle queued schedule not to count as active work, got %+v", w)
	}
}

func TestActiveWorkRealQueuedLoopBecomesIdleBetweenRounds(t *testing.T) {
	a := testApp(t)

	// Start a real 2-round loop with a fast local health check and 10-minute wait.
	r := Run{
		ID:    id(),
		Title: "健康巡检",
		Steps: []Step{{Name: "s1", Node: "local", Action: "health"}},
	}
	loopID, err := a.queueLoop(r, 2, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.endLoop(loopID) }()

	// Wait until round 1 finishes and loop enters queued (idle schedule) state.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var l Loop
		if a.load("loops", loopID, &l) && l.Done == 1 && l.State == "queued" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var l Loop
	if !a.load("loops", loopID, &l) || l.State != "queued" {
		t.Fatalf("expected loop to enter queued state, got %+v", l)
	}

	// Wait briefly for the round-1 worker defer to remove itself from a.workers.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && a.activeWork().Active() {
		time.Sleep(15 * time.Millisecond)
	}
	if w := a.activeWork(); w.Active() {
		t.Fatalf("expected queued loop between rounds to be idle, got %+v", w)
	}

	// Cleanly cancel loop and confirm context cancellation doesn't leave stray state.
	if err := a.endLoop(loopID); err != nil {
		t.Fatal(err)
	}
}
