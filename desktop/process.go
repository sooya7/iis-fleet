package main

import (
	"fmt"
	"os/exec"
	"time"
)

const defaultErrorWaitTimeout = 500 * time.Millisecond

// processScopeError indicates that Fleet could not confirm an isolated process
// ownership boundary (process group on Linux, Job Object on Windows) for a
// local CLI invocation. Callers must surface this error clearly instead of
// attempting unsafe fallback kills.
type processScopeError struct {
	reason string
	cause  error
}

func (e *processScopeError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", e.reason, e.cause)
	}
	return e.reason
}

func (e *processScopeError) Unwrap() error {
	return e.cause
}

func waitBounded(waitCh <-chan error, timeout time.Duration) (error, bool) {
	if timeout <= 0 {
		timeout = defaultErrorWaitTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-waitCh:
		return err, true
	case <-timer.C:
		return nil, false
	}
}

func waitCmdBounded(cmd *exec.Cmd, timeout time.Duration) {
	ch := make(chan error, 1)
	go func() {
		ch <- cmd.Wait()
	}()
	_, _ = waitBounded(ch, timeout)
}
