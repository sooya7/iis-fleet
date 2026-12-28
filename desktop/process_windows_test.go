package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func ignoreTermIfRequested() {}

func prepareControlCmd(cmd *exec.Cmd) {
	quiet(cmd)
}

func writeLocalStub(binDir, name, testExe string) error {
	// Use a .cmd shim so Windows tests exercise nativeCmd's cmd.exe wrapper + Job Object tree cleanup.
	script := fmt.Sprintf("@echo off\r\nset FLEET_PROCESS_HELPER=stub\r\n\"%s\" -test.run=TestProcessTreeHelper -- %%*\r\n", testExe)
	return os.WriteFile(filepath.Join(binDir, name+".cmd"), []byte(script), 0700)
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == winStillActive
}

func TestWindowsUnconfirmedScopeDoesNotMisKill(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("create_job_fails_before_start", func(t *testing.T) {
		cmd := exec.Command(exe, "-test.run=TestProcessTreeHelper")
		terminateJobCalled := false
		ops := defaultWindowsJobOps
		ops.createJob = func() (windows.Handle, error) {
			return 0, errors.New("job creation denied")
		}
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			terminateJobCalled = true
			return nil
		}

		err := runManagedCmdWithOps(context.Background(), cmd, ops)
		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected processScopeError, got %v", err)
		}
		if cmd.Process != nil {
			t.Fatal("process should not have started when Job Object creation failed")
		}
		if terminateJobCalled {
			t.Fatal("terminateJob must not be called when Job Object creation failed")
		}
	})

	t.Run("assign_to_job_fails_surfaces_scope_error", func(t *testing.T) {
		cmd := exec.Command(exe, "-test.run=TestProcessTreeHelper")
		cmd.Env = append(os.Environ(), "FLEET_PROCESS_HELPER=control")
		terminateJobCalled := false
		ops := defaultWindowsJobOps
		ops.assignToJob = func(job, proc windows.Handle) error {
			return errors.New("assign denied")
		}
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			terminateJobCalled = true
			return nil
		}

		err := runManagedCmdWithOps(context.Background(), cmd, ops)
		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected processScopeError, got %v", err)
		}
		if terminateJobCalled {
			t.Fatal("terminateJob must not be called when AssignProcessToJobObject failed")
		}
	})
}
