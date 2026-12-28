package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

func quiet(c *exec.Cmd)                              {}
func protect(data []byte, save bool) ([]byte, error) { return nil, errors.New("仅 Windows 可用") }
func setStartup(v bool) error                        { return errors.New("仅 Windows 可用") }
func activateExisting() bool                         { return false }
func alert(s string)                                 { fmt.Println(s) }
func openFolder(s string) error                      { return nil }
func appDir() string {
	d := os.Getenv("FLEET_TEST_DIR")
	if d == "" {
		d, _ = os.MkdirTemp("", "fleet-dev")
	}
	return d
}
func showApp(a *App, url string) {
	fmt.Println(url)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	<-c
}
func browse() (string, error) { return "", errors.New("可直接填入本机路径") }

func nativeCmd(bin string, args []string) (*exec.Cmd, error) {
	return exec.Command(bin, args...), nil
}

type linuxProcessOps struct {
	getpgid          func(pid int) (int, error)
	killpg           func(pgid int, sig syscall.Signal) error
	gracePeriod      time.Duration
	errorWaitTimeout time.Duration
}

var defaultLinuxProcessOps = linuxProcessOps{
	getpgid: syscall.Getpgid,
	killpg: func(pgid int, sig syscall.Signal) error {
		return syscall.Kill(-pgid, sig)
	},
	gracePeriod:      400 * time.Millisecond,
	errorWaitTimeout: defaultErrorWaitTimeout,
}

func runManagedCmd(ctx context.Context, cmd *exec.Cmd) error {
	return runManagedCmdWithOps(ctx, cmd, defaultLinuxProcessOps)
}

func runManagedCmdWithOps(ctx context.Context, cmd *exec.Cmd, ops linuxProcessOps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		_ = cmd.Wait()
		return &processScopeError{reason: "无法确认本机任务进程归属：未获取到有效进程编号"}
	}
	pid := cmd.Process.Pid
	pgid, pgidErr := ops.getpgid(pid)
	if pgidErr != nil && !errors.Is(pgidErr, syscall.ESRCH) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return &processScopeError{reason: "无法确认本机任务进程组归属", cause: pgidErr}
	}
	if pgidErr == nil && pgid != pid {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return &processScopeError{reason: fmt.Sprintf("无法确认本机任务进程组归属 (pid=%d, pgid=%d)", pid, pgid)}
	}
	groupKnown := pgidErr == nil && pgid == pid

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err := <-waitCh:
		return err
	case <-ctx.Done():
		if !groupKnown {
			<-waitCh
			return ctx.Err()
		}
		if err := terminateProcessGroup(pid, waitCh, ops); err != nil {
			return err
		}
		return ctx.Err()
	}
}

func terminateProcessGroup(pgid int, waitCh <-chan error, ops linuxProcessOps) error {
	if pgid <= 0 {
		_, _ = waitBounded(waitCh, ops.errorWaitTimeout)
		return &processScopeError{reason: "无法确认本机任务进程组编号"}
	}
	err := ops.killpg(pgid, syscall.SIGTERM)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		_, _ = waitBounded(waitCh, ops.errorWaitTimeout)
		return &processScopeError{reason: "停止本机任务进程组失败", cause: err}
	}

	waited := false
	grace := ops.gracePeriod
	if grace <= 0 {
		grace = 400 * time.Millisecond
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	groupGone := errors.Is(err, syscall.ESRCH)
	for !waited || !groupGone {
		select {
		case <-waitCh:
			waited = true
			if errors.Is(ops.killpg(pgid, 0), syscall.ESRCH) {
				groupGone = true
			}
		case <-ticker.C:
			if errors.Is(ops.killpg(pgid, 0), syscall.ESRCH) {
				groupGone = true
			}
		case <-deadline.C:
			goto forceKill
		}
	}
	return nil

forceKill:
	killErr := ops.killpg(pgid, syscall.SIGKILL)
	if killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
		if !waited {
			_, _ = waitBounded(waitCh, ops.errorWaitTimeout)
		}
		return &processScopeError{reason: "强制终止本机任务进程组失败", cause: killErr}
	}
	if !waited {
		<-waitCh
	}
	for i := 0; i < 50; i++ {
		if errors.Is(ops.killpg(pgid, 0), syscall.ESRCH) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}
