package main

import "fmt"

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
