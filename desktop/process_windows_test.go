package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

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

func writeProgressStub(binDir, name, testExe string) error {
	script := fmt.Sprintf("@echo off\r\nset FLEET_PROGRESS_FIXTURE=1\r\n\"%s\" -test.run=TestProgressFixtureHelper -- %%*\r\n", testExe)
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

func newWindowsStubCmd(t *testing.T, mode string) (cmd *exec.Cmd, stubPIDFile, childPIDFile string) {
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

	cmd, err = nativeCmd(filepath.Join(binDir, "claude.cmd"), []string{"-p"})
	if err != nil {
		t.Fatal(err)
	}
	quiet(cmd)
	cmd.Stdin = strings.NewReader("ping")
	cmd.Env = append(os.Environ(),
		"FLEET_STUB_MODE="+mode,
		"FLEET_STUB_PID_FILE="+stubPIDFile,
		"FLEET_CHILD_PID_FILE="+childPIDFile,
	)
	return cmd, stubPIDFile, childPIDFile
}

func assertFileNotExists(t *testing.T, path, label string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s (%s) should not exist; child code ran unexpectedly (stat err=%v)", label, path, err)
	}
}

func TestWindowsLaunchOrderEstablishesJobBeforeChildRuns(t *testing.T) {
	cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "complete")

	var events []string
	var jobHandle windows.Handle
	ops := defaultWindowsJobOps
	ops.createJob = func() (windows.Handle, error) {
		events = append(events, "createJob")
		h, err := defaultWindowsJobOps.createJob()
		jobHandle = h
		return h, err
	}
	ops.configureJob = func(job windows.Handle) error {
		events = append(events, "configureJob")
		return defaultWindowsJobOps.configureJob(job)
	}
	ops.openProcess = func(pid uint32) (windows.Handle, error) {
		events = append(events, "openProcess")
		if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&windows.CREATE_SUSPENDED == 0 {
			t.Errorf("expected CREATE_SUSPENDED flag to be set before cmd.Start")
		}
		assertFileNotExists(t, stubPIDFile, "stub pid file before openProcess")
		assertFileNotExists(t, childPIDFile, "child pid file before openProcess")
		return defaultWindowsJobOps.openProcess(pid)
	}
	ops.assignToJob = func(job, proc windows.Handle) error {
		events = append(events, "assignToJob")
		assertFileNotExists(t, stubPIDFile, "stub pid file before assignToJob")
		assertFileNotExists(t, childPIDFile, "child pid file before assignToJob")
		return defaultWindowsJobOps.assignToJob(job, proc)
	}
	ops.resumeProcess = func(pid uint32) error {
		events = append(events, "resumeProcess")
		assertFileNotExists(t, stubPIDFile, "stub pid file before resumeProcess")
		assertFileNotExists(t, childPIDFile, "child pid file before resumeProcess")
		return defaultWindowsJobOps.resumeProcess(pid)
	}
	ops.closeHandle = func(h windows.Handle) error {
		if h == jobHandle && jobHandle != 0 {
			events = append(events, "closeJob")
		}
		return defaultWindowsJobOps.closeHandle(h)
	}

	if err := runManagedCmdWithOps(context.Background(), cmd, ops); err != nil {
		t.Fatalf("expected managed .cmd stub to complete cleanly, got %v", err)
	}

	want := []string{"createJob", "configureJob", "openProcess", "assignToJob", "resumeProcess", "closeJob"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("unexpected Windows launch lifecycle order: got %v, want %v", events, want)
	}
	_ = waitForPIDFile(t, stubPIDFile, 2*time.Second)
	_ = waitForPIDFile(t, childPIDFile, 2*time.Second)
}

func TestWindowsUnconfirmedScopeFailsClosedWithoutRunningCLI(t *testing.T) {
	controlPID := startUnrelatedControlProcess(t, t.TempDir())

	t.Run("create_job_fails_before_start", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "complete")
		terminateJobCalled := false
		resumeCalled := false
		ops := defaultWindowsJobOps
		ops.createJob = func() (windows.Handle, error) {
			return 0, errors.New("job creation denied")
		}
		ops.resumeProcess = func(pid uint32) error {
			resumeCalled = true
			return nil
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
		if resumeCalled || terminateJobCalled {
			t.Fatalf("unexpected calls: resume=%v terminateJob=%v", resumeCalled, terminateJobCalled)
		}
		assertFileNotExists(t, stubPIDFile, "stub pid file")
		assertFileNotExists(t, childPIDFile, "child pid file")
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})

	t.Run("configure_job_fails_before_start_and_closes_job", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "complete")
		var jobHandle windows.Handle
		jobClosed := 0
		resumeCalled := false
		terminateJobCalled := false
		ops := defaultWindowsJobOps
		ops.createJob = func() (windows.Handle, error) {
			h, err := defaultWindowsJobOps.createJob()
			jobHandle = h
			return h, err
		}
		ops.configureJob = func(job windows.Handle) error {
			return errors.New("configure denied")
		}
		ops.resumeProcess = func(pid uint32) error {
			resumeCalled = true
			return nil
		}
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			terminateJobCalled = true
			return nil
		}
		ops.closeHandle = func(h windows.Handle) error {
			if h == jobHandle && jobHandle != 0 {
				jobClosed++
			}
			return defaultWindowsJobOps.closeHandle(h)
		}

		err := runManagedCmdWithOps(context.Background(), cmd, ops)
		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected processScopeError, got %v", err)
		}
		if cmd.Process != nil {
			t.Fatal("process should not have started when Job Object configuration failed")
		}
		if jobClosed != 1 {
			t.Fatalf("expected job handle to be closed once, got %d", jobClosed)
		}
		if resumeCalled || terminateJobCalled {
			t.Fatalf("unexpected calls: resume=%v terminateJob=%v", resumeCalled, terminateJobCalled)
		}
		assertFileNotExists(t, stubPIDFile, "stub pid file")
		assertFileNotExists(t, childPIDFile, "child pid file")
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})

	t.Run("open_process_fails_before_resume", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "complete")
		var jobHandle windows.Handle
		jobClosed := 0
		resumeCalled := false
		terminateJobCalled := false
		ops := defaultWindowsJobOps
		ops.createJob = func() (windows.Handle, error) {
			h, err := defaultWindowsJobOps.createJob()
			jobHandle = h
			return h, err
		}
		ops.openProcess = func(pid uint32) (windows.Handle, error) {
			return 0, errors.New("open process denied")
		}
		ops.resumeProcess = func(pid uint32) error {
			resumeCalled = true
			return nil
		}
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			terminateJobCalled = true
			return nil
		}
		ops.closeHandle = func(h windows.Handle) error {
			if h == jobHandle && jobHandle != 0 {
				jobClosed++
			}
			return defaultWindowsJobOps.closeHandle(h)
		}

		err := runManagedCmdWithOps(context.Background(), cmd, ops)
		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected processScopeError, got %v", err)
		}
		if resumeCalled || terminateJobCalled {
			t.Fatalf("unexpected calls: resume=%v terminateJob=%v", resumeCalled, terminateJobCalled)
		}
		if jobClosed != 1 {
			t.Fatalf("expected job handle to be closed once, got %d", jobClosed)
		}
		if cmd.Process != nil {
			waitForProcessExit(t, "suspended child", cmd.Process.Pid, 2*time.Second)
		}
		assertFileNotExists(t, stubPIDFile, "stub pid file")
		assertFileNotExists(t, childPIDFile, "child pid file")
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})

	t.Run("assign_to_job_fails_before_resume", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "complete")
		var jobHandle windows.Handle
		jobClosed := 0
		resumeCalled := false
		terminateJobCalled := false
		terminateOneCalled := false
		ops := defaultWindowsJobOps
		ops.createJob = func() (windows.Handle, error) {
			h, err := defaultWindowsJobOps.createJob()
			jobHandle = h
			return h, err
		}
		ops.assignToJob = func(job, proc windows.Handle) error {
			return errors.New("assign denied")
		}
		ops.resumeProcess = func(pid uint32) error {
			resumeCalled = true
			return nil
		}
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			terminateJobCalled = true
			return nil
		}
		ops.terminateOne = func(proc windows.Handle, code uint32) error {
			terminateOneCalled = true
			return defaultWindowsJobOps.terminateOne(proc, code)
		}
		ops.closeHandle = func(h windows.Handle) error {
			if h == jobHandle && jobHandle != 0 {
				jobClosed++
			}
			return defaultWindowsJobOps.closeHandle(h)
		}

		err := runManagedCmdWithOps(context.Background(), cmd, ops)
		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected processScopeError, got %v", err)
		}
		if resumeCalled {
			t.Fatal("resumeProcess must not be called when AssignProcessToJobObject failed")
		}
		if terminateJobCalled {
			t.Fatal("terminateJob must not be called when AssignProcessToJobObject failed")
		}
		if !terminateOneCalled {
			t.Fatal("expected suspended child process to be terminated directly on assign failure")
		}
		if jobClosed != 1 {
			t.Fatalf("expected job handle to be closed once, got %d", jobClosed)
		}
		if cmd.Process != nil {
			waitForProcessExit(t, "suspended child", cmd.Process.Pid, 2*time.Second)
		}
		assertFileNotExists(t, stubPIDFile, "stub pid file")
		assertFileNotExists(t, childPIDFile, "child pid file")
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})

	t.Run("resume_fails_terminates_job_and_closes", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "complete")
		var jobHandle windows.Handle
		jobClosed := 0
		terminateJobCalled := false
		ops := defaultWindowsJobOps
		ops.createJob = func() (windows.Handle, error) {
			h, err := defaultWindowsJobOps.createJob()
			jobHandle = h
			return h, err
		}
		ops.resumeProcess = func(pid uint32) error {
			return errors.New("resume denied")
		}
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			terminateJobCalled = true
			return defaultWindowsJobOps.terminateJob(job, code)
		}
		ops.closeHandle = func(h windows.Handle) error {
			if h == jobHandle && jobHandle != 0 {
				jobClosed++
			}
			return defaultWindowsJobOps.closeHandle(h)
		}

		err := runManagedCmdWithOps(context.Background(), cmd, ops)
		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) {
			t.Fatalf("expected processScopeError, got %v", err)
		}
		if !terminateJobCalled {
			t.Fatal("expected terminateJob to be called when resumeProcess failed after job assignment")
		}
		if jobClosed != 1 {
			t.Fatalf("expected job handle to be closed once, got %d", jobClosed)
		}
		if cmd.Process != nil {
			waitForProcessExit(t, "suspended child", cmd.Process.Pid, 2*time.Second)
		}
		assertFileNotExists(t, stubPIDFile, "stub pid file")
		assertFileNotExists(t, childPIDFile, "child pid file")
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}
	})
}

func TestWindowsTerminateJobErrorReturnsBoundedAndReleasesJob(t *testing.T) {
	controlPID := startUnrelatedControlProcess(t, t.TempDir())

	t.Run("bounded_return_when_process_does_not_exit", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "block_ignore_term")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var mu sync.Mutex
		var jobHandle windows.Handle
		jobClosed := 0
		ops := defaultWindowsJobOps
		ops.errorWaitTimeout = 80 * time.Millisecond
		ops.createJob = func() (windows.Handle, error) {
			h, err := defaultWindowsJobOps.createJob()
			mu.Lock()
			jobHandle = h
			mu.Unlock()
			return h, err
		}
		termErr := errors.New("terminate job denied")
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			return termErr
		}
		ops.closeHandle = func(h windows.Handle) error {
			mu.Lock()
			isJob := h == jobHandle && jobHandle != 0
			if isJob {
				jobClosed++
			}
			mu.Unlock()
			if isJob {
				// Defer actual OS handle close until t.Cleanup so the child stays alive
				// during this assertion and deterministically proves we do not block forever on <-waitCh.
				return nil
			}
			return defaultWindowsJobOps.closeHandle(h)
		}
		t.Cleanup(func() {
			mu.Lock()
			h := jobHandle
			jobHandle = 0
			mu.Unlock()
			if h != 0 {
				_ = defaultWindowsJobOps.closeHandle(h)
			}
		})

		done := make(chan error, 1)
		go func() {
			done <- runManagedCmdWithOps(ctx, cmd, ops)
		}()

		stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
		childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)

		start := time.Now()
		cancel()

		var err error
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runManagedCmdWithOps blocked on <-waitCh after terminateJob returned an error")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("expected bounded return after terminateJob error, took %v", elapsed)
		}

		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) || !errors.Is(err, termErr) {
			t.Fatalf("expected processScopeError wrapping termErr, got %v", err)
		}
		mu.Lock()
		closedCount := jobClosed
		h := jobHandle
		jobHandle = 0
		mu.Unlock()
		if closedCount != 1 {
			t.Fatalf("expected owned job handle to be released once, got %d", closedCount)
		}
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was touched", controlPID)
		}

		// Now close the real job handle and verify KILL_ON_JOB_CLOSE cleans up stub + child.
		_ = defaultWindowsJobOps.closeHandle(h)
		waitForProcessExit(t, "stub", stubPID, 2*time.Second)
		waitForProcessExit(t, "child", childPID, 2*time.Second)
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was killed on job close", controlPID)
		}
	})

	t.Run("real_job_close_releases_and_cleans_up_tree", func(t *testing.T) {
		cmd, stubPIDFile, childPIDFile := newWindowsStubCmd(t, "block_ignore_term")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var mu sync.Mutex
		var jobHandle windows.Handle
		jobClosed := 0
		ops := defaultWindowsJobOps
		ops.errorWaitTimeout = 500 * time.Millisecond
		ops.createJob = func() (windows.Handle, error) {
			h, err := defaultWindowsJobOps.createJob()
			mu.Lock()
			jobHandle = h
			mu.Unlock()
			return h, err
		}
		termErr := errors.New("terminate job denied")
		ops.terminateJob = func(job windows.Handle, code uint32) error {
			return termErr
		}
		ops.closeHandle = func(h windows.Handle) error {
			mu.Lock()
			if h == jobHandle && jobHandle != 0 {
				jobClosed++
			}
			mu.Unlock()
			return defaultWindowsJobOps.closeHandle(h)
		}

		done := make(chan error, 1)
		go func() {
			done <- runManagedCmdWithOps(ctx, cmd, ops)
		}()

		stubPID := waitForPIDFile(t, stubPIDFile, 5*time.Second)
		childPID := waitForPIDFile(t, childPIDFile, 5*time.Second)

		cancel()

		var err error
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runManagedCmdWithOps blocked after terminateJob returned an error")
		}

		var scopeErr *processScopeError
		if !errors.As(err, &scopeErr) || !errors.Is(err, termErr) {
			t.Fatalf("expected processScopeError wrapping termErr, got %v", err)
		}
		mu.Lock()
		closedCount := jobClosed
		mu.Unlock()
		if closedCount != 1 {
			t.Fatalf("expected owned job handle to be released once, got %d", closedCount)
		}
		waitForProcessExit(t, "stub", stubPID, 2*time.Second)
		waitForProcessExit(t, "child", childPID, 2*time.Second)
		if !isProcessAlive(controlPID) {
			t.Fatalf("unrelated control process (pid=%d) was killed", controlPID)
		}
	})
}
