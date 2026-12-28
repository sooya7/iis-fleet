package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func ignoreTermIfRequested() {
	signal.Ignore(syscall.SIGTERM)
}

func prepareControlCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func writeLocalStub(binDir, name, testExe string) error {
	script := fmt.Sprintf("#!/bin/sh\nFLEET_PROCESS_HELPER=stub exec %q -test.run=TestProcessTreeHelper -- \"$@\"\n", testExe)
	return os.WriteFile(filepath.Join(binDir, name), []byte(script), 0700)
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	if idx := strings.LastIndex(string(data), ") "); idx >= 0 && idx+2 < len(data) {
		if data[idx+2] == 'Z' {
			return false
		}
	}
	return true
}

func TestLinuxUnconfirmedScopeDoesNotKillGroup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=TestProcessTreeHelper")
	cmd.Env = append(os.Environ(), "FLEET_PROCESS_HELPER=control")

	killpgCalled := false
	ops := linuxProcessOps{
		getpgid: func(pid int) (int, error) {
			// Simulate mismatched process group ownership.
			return pid + 1, nil
		},
		killpg: func(pgid int, sig syscall.Signal) error {
			killpgCalled = true
			return nil
		},
		gracePeriod: 100 * time.Millisecond,
	}

	err = runManagedCmdWithOps(context.Background(), cmd, ops)
	var scopeErr *processScopeError
	if !errors.As(err, &scopeErr) {
		t.Fatalf("expected processScopeError, got %v", err)
	}
	if killpgCalled {
		t.Fatal("killpg must NOT be called when process group scope cannot be confirmed")
	}
}

func TestLinuxTerminateGroupErrorReturnsBounded(t *testing.T) {
	controlPID := startUnrelatedControlProcess(t, t.TempDir())

	t.Run("sigterm_error_returns_bounded", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		stateDir := t.TempDir()
		stubPIDFile := filepath.Join(stateDir, "stub.pid")
		childPIDFile := filepath.Join(stateDir, "child.pid")

		cmd := exec.Command(exe, "-test.run=TestProcessTreeHelper")
		cmd.Env = append(os.Environ(),
			"FLEET_PROCESS_HELPER=stub",
			"FLEET_STUB_MODE=block_ignore_term",
			"FLEET_STUB_PID_FILE="+stubPIDFile,
			"FLEET_CHILD_PID_FILE="+childPIDFile,
		)

		termErr := errors.New("killpg sigterm denied")
		ops := defaultLinuxProcessOps
		ops.errorWaitTimeout = 80 * time.Millisecond
		ops.killpg = func(pgid int, sig syscall.Signal) error {
			if sig == syscall.SIGTERM {
				return termErr
			}
			return defaultLinuxProcessOps.killpg(pgid, sig)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			done <- runManagedCmdWithOps(ctx, cmd, ops)
		}()

		stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
		childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)
		t.Cleanup(func() {
			_ = syscall.Kill(-stubPID, syscall.SIGKILL)
			waitForProcessExit(t, "stub", stubPID, 2*time.Second)
			waitForProcessExit(t, "child", childPID, 2*time.Second)
		})

		start := time.Now()
		cancel()

		var runErr error
		select {
		case runErr = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runManagedCmdWithOps blocked on <-waitCh after SIGTERM error")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("expected bounded return after SIGTERM error, took %v", elapsed)
		}
		var scopeErr *processScopeError
		if !errors.As(runErr, &scopeErr) || !errors.Is(runErr, termErr) {
			t.Fatalf("expected processScopeError wrapping termErr, got %v", runErr)
		}
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})

	t.Run("sigkill_error_returns_bounded", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		stateDir := t.TempDir()
		stubPIDFile := filepath.Join(stateDir, "stub.pid")
		childPIDFile := filepath.Join(stateDir, "child.pid")

		cmd := exec.Command(exe, "-test.run=TestProcessTreeHelper")
		cmd.Env = append(os.Environ(),
			"FLEET_PROCESS_HELPER=stub",
			"FLEET_STUB_MODE=block_ignore_term",
			"FLEET_STUB_PID_FILE="+stubPIDFile,
			"FLEET_CHILD_PID_FILE="+childPIDFile,
		)

		killErr := errors.New("killpg sigkill denied")
		ops := defaultLinuxProcessOps
		ops.gracePeriod = 60 * time.Millisecond
		ops.errorWaitTimeout = 80 * time.Millisecond
		ops.killpg = func(pgid int, sig syscall.Signal) error {
			if sig == syscall.SIGKILL {
				return killErr
			}
			return defaultLinuxProcessOps.killpg(pgid, sig)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			done <- runManagedCmdWithOps(ctx, cmd, ops)
		}()

		stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
		childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)
		t.Cleanup(func() {
			_ = syscall.Kill(-stubPID, syscall.SIGKILL)
			waitForProcessExit(t, "stub", stubPID, 2*time.Second)
			waitForProcessExit(t, "child", childPID, 2*time.Second)
		})

		start := time.Now()
		cancel()

		var runErr error
		select {
		case runErr = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runManagedCmdWithOps blocked on <-waitCh after SIGKILL error")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("expected bounded return after SIGKILL error, took %v", elapsed)
		}
		var scopeErr *processScopeError
		if !errors.As(runErr, &scopeErr) || !errors.Is(runErr, killErr) {
			t.Fatalf("expected processScopeError wrapping killErr, got %v", runErr)
		}
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})
}
