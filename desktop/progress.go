package main

import "io"

// StepProgress holds bounded, non-sensitive live activity metadata for an
// actively running local workflow step. Raw stdout/stderr, prompts, paths,
// credentials, and model reasoning are never stored here.
type StepProgress struct {
	Step         string `json:"step"`
	Node         string `json:"node"`
	Agent        string `json:"agent"`
	StartedAt    int64  `json:"startedAt"`
	LastOutputAt int64  `json:"lastOutputAt"`
	OutputEvents int64  `json:"outputEvents"`
}

// activityWriter forwards writes to dst and notifies onWrite for every
// non-empty write without retaining any payload bytes.
type activityWriter struct {
	dst     io.Writer
	onWrite func(int)
}

func (w *activityWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 && w.onWrite != nil {
		w.onWrite(n)
	}
	return n, err
}

func (a *App) startStepProgress(runID, step, node, agent string) {
	if runID == "" || step == "" {
		return
	}
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	if a.progress == nil {
		a.progress = map[string]StepProgress{}
	}
	a.progress[runID] = StepProgress{
		Step:      step,
		Node:      node,
		Agent:     agent,
		StartedAt: now(),
	}
}

func (a *App) recordStepOutput(runID, step string) {
	if runID == "" || step == "" {
		return
	}
	ts := now()
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	cur, ok := a.progress[runID]
	if !ok || cur.Step != step {
		return
	}
	cur.LastOutputAt = ts
	cur.OutputEvents++
	a.progress[runID] = cur
}

func (a *App) clearRunProgress(runID string) {
	if runID == "" {
		return
	}
	a.progressMu.Lock()
	delete(a.progress, runID)
	a.progressMu.Unlock()
}

func (a *App) progressSnapshot() map[string]StepProgress {
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	out := make(map[string]StepProgress, len(a.progress))
	for k, v := range a.progress {
		out[k] = v
	}
	return out
}
