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

func writeProgressStub(binDir, name, testExe string) error {
	script := fmt.Sprintf("#!/bin/sh\nFLEET_PROGRESS_FIXTURE=1 exec %q -test.run=TestProgressFixtureHelper -- \"$@\"\n", testExe)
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
