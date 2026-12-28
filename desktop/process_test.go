package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestProcessTreeHelper is invoked only when FLEET_PROCESS_HELPER is set.
// It acts as an isolated, harmless local CLI stub, its controllable child
// process, or an unrelated control process outside Fleet's task.
func TestProcessTreeHelper(t *testing.T) {
	role := os.Getenv("FLEET_PROCESS_HELPER")
	if role == "" {
		return
	}
	switch role {
	case "child":
		if os.Getenv("FLEET_STUB_MODE") == "block_ignore_term" {
			ignoreTermIfRequested()
		}
		writePIDFile(os.Getenv("FLEET_CHILD_PID_FILE"), os.Getpid())
		if os.Getenv("FLEET_STUB_MODE") == "complete" {
			os.Exit(0)
		}
		time.Sleep(60 * time.Second)
		os.Exit(0)

	case "control":
		writePIDFile(os.Getenv("FLEET_CONTROL_PID_FILE"), os.Getpid())
		time.Sleep(60 * time.Second)
		os.Exit(0)

	case "stub":
		_, _ = io.ReadAll(os.Stdin)
		writePIDFile(os.Getenv("FLEET_STUB_PID_FILE"), os.Getpid())

		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		child := exec.Command(exe, "-test.run=TestProcessTreeHelper")
		child.Env = append(os.Environ(), "FLEET_PROCESS_HELPER=child")
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		if os.Getenv("FLEET_STUB_MODE") == "complete" {
			if err := child.Wait(); err != nil {
				os.Exit(4)
			}
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"result": "stub-ok"})
			os.Exit(0)
		}
		// Block until Fleet stops or times out this task.
		_ = child.Wait()
		os.Exit(0)
	}
}

func writePIDFile(path string, pid int) {
	if path == "" {
		return
	}
	tmp := path + ".tmp"
	_ = os.WriteFile(tmp, []byte(strconv.Itoa(pid)), 0600)
	_ = os.Rename(tmp, path)
}

func waitForPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); convErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for PID file %s", path)
	return 0
}

func waitForProcessExit(t *testing.T, label string, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isProcessAlive(pid) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s (pid=%d) is still running after %v", label, pid, timeout)
}

func startUnrelatedControlProcess(t *testing.T, dir string) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "control.pid")
	cmd := exec.Command(exe, "-test.run=TestProcessTreeHelper")
	cmd.Env = append(os.Environ(),
		"FLEET_PROCESS_HELPER=control",
		"FLEET_CONTROL_PID_FILE="+pidFile,
	)
	prepareControlCmd(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	pid := waitForPIDFile(t, pidFile, 5*time.Second)
	if !isProcessAlive(pid) {
		t.Fatalf("unrelated control process (pid=%d) failed to stay alive", pid)
	}
	return pid
}

func setupIsolatedLocalStub(t *testing.T, mode string) (stubPIDFile, childPIDFile string) {
	t.Helper()
	binDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeLocalStub(binDir, "claude", exe); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	stubPIDFile = filepath.Join(stateDir, "stub.pid")
	childPIDFile = filepath.Join(stateDir, "child.pid")

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEET_STUB_MODE", mode)
	t.Setenv("FLEET_STUB_PID_FILE", stubPIDFile)
	t.Setenv("FLEET_CHILD_PID_FILE", childPIDFile)
	return stubPIDFile, childPIDFile
}

func TestLocalRunStopKillsProcessTreeAndKeepsControl(t *testing.T) {
	a := testApp(t)
	stubPIDFile, childPIDFile := setupIsolatedLocalStub(t, "block_ignore_term")
	controlPID := startUnrelatedControlProcess(t, t.TempDir())

	runID := id()
	if _, err := a.start(Run{
		ID:    runID,
		Title: "stop-tree-test",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "desk", Prompt: "ping", Timeout: 30}},
	}); err != nil {
		t.Fatal(err)
	}

	stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
	childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)
	if !isProcessAlive(childPID) {
		t.Fatalf("expected child process (pid=%d) to be alive before stop", childPID)
	}

	if _, err := a.api(context.Background(), "control", input{ID: runID, Op: "cancel"}); err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()

	var r Run
	if !a.load("runs", runID, &r) {
		t.Fatal("missing run record")
	}
	if r.State != "cancelled" || r.Results["s1"].State != "cancelled" {
		t.Fatalf("expected cancelled run & step, got run=%q step=%q output=%q", r.State, r.Results["s1"].State, r.Results["s1"].Output)
	}

	waitForProcessExit(t, "stub", stubPID, 2*time.Second)
	waitForProcessExit(t, "child", childPID, 2*time.Second)
	if !isProcessAlive(controlPID) {
		t.Fatalf("unrelated control process (pid=%d) was killed by Fleet stop", controlPID)
	}
}

func TestLocalRunTimeoutKillsProcessTreeAndDistinguishesFromStop(t *testing.T) {
	a := testApp(t)
	stubPIDFile, childPIDFile := setupIsolatedLocalStub(t, "block_ignore_term")
	controlPID := startUnrelatedControlProcess(t, t.TempDir())

	runID := id()
	if _, err := a.start(Run{
		ID:    runID,
		Title: "timeout-tree-test",
		Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "desk", Prompt: "ping", Timeout: 1}},
	}); err != nil {
		t.Fatal(err)
	}

	stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
	childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)
	a.wg.Wait()

	var r Run
	if !a.load("runs", runID, &r) {
		t.Fatal("missing run record")
	}
	if r.Results["s1"].State != "timeout" {
		t.Fatalf("expected step state timeout (distinct from cancelled), got run=%q step=%q output=%q", r.State, r.Results["s1"].State, r.Results["s1"].Output)
	}
	if r.State != "failed" {
		t.Fatalf("expected run state failed on timeout, got %q", r.State)
	}

	waitForProcessExit(t, "stub", stubPID, 2*time.Second)
	waitForProcessExit(t, "child", childPID, 2*time.Second)
	if !isProcessAlive(controlPID) {
		t.Fatalf("unrelated control process (pid=%d) was killed by Fleet timeout", controlPID)
	}
}

func TestLocalChatStopVsTimeoutAndNormalCompletion(t *testing.T) {
	t.Run("manual_stop", func(t *testing.T) {
		a := testApp(t)
		s := a.settings()
		s.Chat = "local"
		s.LocalAgent = "claude"
		if err := a.configure(s, "", false); err != nil {
			t.Fatal(err)
		}
		stubPIDFile, childPIDFile := setupIsolatedLocalStub(t, "block_ignore_term")
		controlPID := startUnrelatedControlProcess(t, t.TempDir())

		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			a.chatHTTP(rec, httptest.NewRequest("POST", "/api/chat", nil), "请等待")
			close(done)
		}()

		stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
		childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)

		if _, err := a.api(context.Background(), "stop", input{}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("chatHTTP did not finish after /api/stop")
		}

		body := rec.Body.String()
		if !strings.Contains(body, "回复已停止") || strings.Contains(body, "回复已超时") {
			t.Fatalf("expected manual stop error 回复已停止, got %s", body)
		}
		waitForProcessExit(t, "stub", stubPID, 2*time.Second)
		waitForProcessExit(t, "child", childPID, 2*time.Second)
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was killed by chat stop", controlPID)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		a := testApp(t)
		a.chatTimeout = 1 * time.Second
		s := a.settings()
		s.Chat = "local"
		s.LocalAgent = "claude"
		if err := a.configure(s, "", false); err != nil {
			t.Fatal(err)
		}
		stubPIDFile, childPIDFile := setupIsolatedLocalStub(t, "block_ignore_term")
		controlPID := startUnrelatedControlProcess(t, t.TempDir())

		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			a.chatHTTP(rec, httptest.NewRequest("POST", "/api/chat", nil), "请超时")
			close(done)
		}()

		stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
		childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("chatHTTP did not finish after chatTimeout")
		}

		body := rec.Body.String()
		if !strings.Contains(body, "回复已超时") || strings.Contains(body, "回复已停止") {
			t.Fatalf("expected timeout error 回复已超时 (distinct from 回复已停止), got %s", body)
		}
		waitForProcessExit(t, "stub", stubPID, 2*time.Second)
		waitForProcessExit(t, "child", childPID, 2*time.Second)
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was killed by chat timeout", controlPID)
		}
	})

	t.Run("normal_completion", func(t *testing.T) {
		a := testApp(t)
		s := a.settings()
		s.Chat = "local"
		s.LocalAgent = "claude"
		if err := a.configure(s, "", false); err != nil {
			t.Fatal(err)
		}
		_, _ = setupIsolatedLocalStub(t, "complete")

		// 1. Normal completion via desktop chat entry.
		rec := httptest.NewRecorder()
		a.chatHTTP(rec, httptest.NewRequest("POST", "/api/chat", nil), "正常提问")
		body := rec.Body.String()
		if !strings.Contains(body, "stub-ok") || strings.Contains(body, "回复已停止") || strings.Contains(body, "回复已超时") {
			t.Fatalf("unexpected normal chat response: %s", body)
		}
		msgs := entries[Entry](a, "messages")
		if len(msgs) < 2 || msgs[len(msgs)-1].State != "done" || msgs[len(msgs)-1].Text != "stub-ok" {
			t.Fatalf("unexpected normal chat message state: %+v", msgs)
		}

		// 2. Normal completion via desktop run entry.
		runID := id()
		if _, err := a.start(Run{
			ID:    runID,
			Title: "normal-run-test",
			Steps: []Step{{Name: "s1", Node: "local", Agent: "claude", Action: "ask", Project: "desk", Prompt: "ping", Timeout: 10}},
		}); err != nil {
			t.Fatal(err)
		}
		a.wg.Wait()

		var r Run
		if !a.load("runs", runID, &r) {
			t.Fatal("missing run record")
		}
		if r.State != "success" || r.Results["s1"].State != "success" || r.Results["s1"].Output != "stub-ok" {
			t.Fatalf("expected normal run success, got run=%q step=%+v", r.State, r.Results["s1"])
		}
	})
}

func TestProcessScopeErrorFormat(t *testing.T) {
	err := &processScopeError{reason: "无法确认边界", cause: fmt.Errorf("denied")}
	if !strings.Contains(err.Error(), "无法确认边界") || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("unexpected error string: %s", err.Error())
	}
}
