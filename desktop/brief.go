package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	bolt "go.etcd.io/bbolt"
)

type RunBrief struct {
	RunID           string `json:"runId"`
	Title           string `json:"title"`
	State           string `json:"state"`
	Label           string `json:"label"`
	Recovered       bool   `json:"recovered,omitempty"`
	TotalSteps      int    `json:"totalSteps"`
	DoneSteps       int    `json:"doneSteps"`
	FailedSteps     int    `json:"failedSteps,omitempty"`
	CancelledSteps  int    `json:"cancelledSteps,omitempty"`
	UncertainSteps  int    `json:"uncertainSteps,omitempty"`
	FirstIssueStep  int    `json:"firstIssueStep,omitempty"`
	FirstIssueState string `json:"firstIssueState,omitempty"`
	FirstIssueLabel string `json:"firstIssueLabel,omitempty"`
}

type scheduleBriefState struct {
	LastState string `json:"lastState"`
	LastSig   string `json:"lastSig"`
	LastRunID string `json:"lastRunId,omitempty"`
}

func cleanSpaces(raw string) string {
	return strings.Join(strings.Fields(raw), " ")
}

func defaultBriefLabel(r Run) string {
	if r.LoopID != "" {
		return "循环任务"
	}
	if len(r.Steps) > 0 {
		switch r.Steps[0].Action {
		case "health":
			return "节点状态检查"
		case "version":
			return "CLI 版本检查"
		case "ask":
			return "Agent 任务"
		}
	}
	return "后台任务"
}

func isPromptDerivedTitle(base string, steps []Step) bool {
	if base == "" {
		return true
	}
	lowBase := strings.ToLower(base)
	for _, s := range steps {
		normPrompt := cleanSpaces(s.Prompt)
		if normPrompt == "" {
			continue
		}
		lowPrompt := strings.ToLower(normPrompt)
		if strings.HasPrefix(lowPrompt, lowBase) || strings.HasPrefix(lowBase, lowPrompt) || strings.Contains(lowPrompt, lowBase) {
			return true
		}
	}
	return false
}

func briefTitle(r Run) string {
	raw := cleanSpaces(r.Title)
	base := raw
	suffix := ""
	if idx := strings.LastIndex(raw, " · 第 "); idx >= 0 && strings.HasSuffix(raw, "轮") {
		suffix = raw[idx:]
		base = strings.TrimSpace(raw[:idx])
	}
	if isPromptDerivedTitle(base, r.Steps) {
		return cut(defaultBriefLabel(r)+suffix, 60)
	}
	return cut(base+suffix, 60)
}

func normalizeRunState(raw string) string {
	switch raw {
	case "success", "failed", "cancelled", "uncertain":
		return raw
	default:
		return "uncertain"
	}
}

func runStateLabel(state string, recovered bool) string {
	switch state {
	case "success":
		if recovered {
			return "已恢复（已完成）"
		}
		return "已完成"
	case "failed":
		return "失败"
	case "cancelled":
		return "已取消"
	default:
		return "结果待核对"
	}
}

func buildRunBrief(r Run, recovered bool) (RunBrief, string) {
	title := briefTitle(r)
	state := normalizeRunState(r.State)

	var (
		total               int
		done                int
		failed              int
		cancelled           int
		uncertain           int
		firstFailStep       int
		firstFailState      string
		firstFailLabel      string
		firstUncertainStep  int
		firstUncertainState string
		firstUncertainLabel string
	)

	recordStep := func(stepNum int, stepState string, present bool) {
		if !present {
			if state != "cancelled" {
				uncertain++
				if firstUncertainStep == 0 && stepNum > 0 {
					firstUncertainStep = stepNum
					firstUncertainState = "unknown"
					firstUncertainLabel = "状态未知"
				}
			}
			return
		}
		switch stepState {
		case "success":
			done++
		case "failed":
			failed++
			if firstFailStep == 0 && stepNum > 0 {
				firstFailStep = stepNum
				firstFailState = "failed"
				firstFailLabel = "失败"
			}
		case "timeout":
			failed++
			if firstFailStep == 0 && stepNum > 0 {
				firstFailStep = stepNum
				firstFailState = "timeout"
				firstFailLabel = "超时"
			}
		case "blocked":
			failed++
			if firstFailStep == 0 && stepNum > 0 {
				firstFailStep = stepNum
				firstFailState = "blocked"
				firstFailLabel = "受阻"
			}
		case "cancelled":
			cancelled++
		case "uncertain":
			uncertain++
			if firstUncertainStep == 0 && stepNum > 0 {
				firstUncertainStep = stepNum
				firstUncertainState = "uncertain"
				firstUncertainLabel = "待核对"
			}
		case "queued", "running", "sending":
			if state == "cancelled" {
				cancelled++
			} else {
				uncertain++
				if firstUncertainStep == 0 && stepNum > 0 {
					firstUncertainStep = stepNum
					firstUncertainState = "uncertain"
					firstUncertainLabel = "待核对"
				}
			}
		default:
			uncertain++
			if firstUncertainStep == 0 && stepNum > 0 {
				firstUncertainStep = stepNum
				firstUncertainState = "unknown"
				firstUncertainLabel = "状态未知"
			}
		}
	}

	if len(r.Steps) > 0 {
		total = len(r.Steps)
		for i, s := range r.Steps {
			res, ok := r.Results[s.Name]
			recordStep(i+1, res.State, ok)
		}
	} else if len(r.Results) > 0 {
		total = len(r.Results)
		keys := make([]string, 0, len(r.Results))
		for k := range r.Results {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			recordStep(0, r.Results[k].State, true)
		}
	}

	// Ensure truthful run-level state if step results contradict "success".
	if state == "success" && total > 0 && done != total {
		switch {
		case uncertain > 0:
			state = "uncertain"
		case failed > 0:
			state = "failed"
		case cancelled > 0:
			state = "cancelled"
		default:
			state = "uncertain"
		}
	}
	if state != "success" {
		recovered = false
	}

	brief := RunBrief{
		RunID:          r.ID,
		Title:          title,
		State:          state,
		Label:          runStateLabel(state, recovered),
		Recovered:      recovered,
		TotalSteps:     total,
		DoneSteps:      done,
		FailedSteps:    failed,
		CancelledSteps: cancelled,
		UncertainSteps: uncertain,
	}

	switch state {
	case "failed":
		if firstFailStep > 0 {
			brief.FirstIssueStep = firstFailStep
			brief.FirstIssueState = firstFailState
			brief.FirstIssueLabel = firstFailLabel
		}
	case "uncertain":
		if firstUncertainStep > 0 {
			brief.FirstIssueStep = firstUncertainStep
			brief.FirstIssueState = firstUncertainState
			brief.FirstIssueLabel = firstUncertainLabel
		} else if firstFailStep > 0 {
			brief.FirstIssueStep = firstFailStep
			brief.FirstIssueState = firstFailState
			brief.FirstIssueLabel = firstFailLabel
		}
	}

	return brief, formatRunBriefText(brief)
}

func formatRunBriefText(b RunBrief) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("任务「%s」%s", b.Title, b.Label))

	if b.TotalSteps > 0 {
		switch b.State {
		case "success":
			parts = append(parts, fmt.Sprintf("共 %d/%d 步成功", b.DoneSteps, b.TotalSteps))
		case "failed":
			parts = append(parts, fmt.Sprintf("%d/%d 步成功", b.DoneSteps, b.TotalSteps))
			if b.FirstIssueStep > 0 && b.FirstIssueLabel != "" {
				parts = append(parts, fmt.Sprintf("首个异常：第 %d 步（%s）", b.FirstIssueStep, b.FirstIssueLabel))
			}
		case "cancelled":
			parts = append(parts, fmt.Sprintf("%d/%d 步成功，已停止", b.DoneSteps, b.TotalSteps))
		default:
			parts = append(parts, fmt.Sprintf("已确认 %d/%d 步", b.DoneSteps, b.TotalSteps))
			if b.FirstIssueStep > 0 && b.FirstIssueLabel != "" {
				parts = append(parts, fmt.Sprintf("第 %d 步（%s）", b.FirstIssueStep, b.FirstIssueLabel))
			} else {
				parts = append(parts, "结果尚未确认")
			}
		}
	} else if b.State == "uncertain" {
		parts = append(parts, "结果尚未确认")
	}

	return strings.Join(parts, " · ")
}

func briefSignature(b RunBrief) string {
	return fmt.Sprintf("%s:%d/%d:%d:%s", b.State, b.DoneSteps, b.TotalSteps, b.FirstIssueStep, b.FirstIssueState)
}

func (a *App) recordRunBrief(r *Run) (bool, error) {
	if r == nil || r.ID == "" {
		return false, nil
	}
	var emitted bool
	err := a.db.Update(func(t *bolt.Tx) error {
		runsB := t.Bucket([]byte("runs"))
		msgsB := t.Bucket([]byte("messages"))
		briefsB := t.Bucket([]byte("briefs"))

		cur := *r
		cur.Updated = now()
		r.Updated = cur.Updated
		if raw := runsB.Get([]byte(r.ID)); raw != nil {
			var stored Run
			if json.Unmarshal(raw, &stored) == nil && stored.BriefedState != "" && cur.BriefedState == "" {
				cur.BriefedState = stored.BriefedState
			}
		}

		brief, text := buildRunBrief(cur, false)
		if cur.BriefedState == brief.State {
			if data, e := json.Marshal(cur); e != nil {
				return e
			} else if e := runsB.Put([]byte(cur.ID), data); e != nil {
				return e
			}
			return nil
		}

		suppress := false
		if cur.LoopID != "" {
			scheduleKey := "loop:" + cur.LoopID
			var prev scheduleBriefState
			if raw := briefsB.Get([]byte(scheduleKey)); raw != nil {
				_ = json.Unmarshal(raw, &prev)
			}
			sig := briefSignature(brief)
			switch brief.State {
			case "success":
				if prev.LastState == "success" && prev.LastSig == sig {
					suppress = true
				} else if prev.LastState == "failed" || prev.LastState == "uncertain" {
					brief, text = buildRunBrief(cur, true)
				}
			default:
				if prev.LastState == brief.State && prev.LastSig == sig {
					suppress = true
				}
			}
			nextPrev := scheduleBriefState{
				LastState: brief.State,
				LastSig:   sig,
				LastRunID: cur.ID,
			}
			if data, e := json.Marshal(nextPrev); e != nil {
				return e
			} else if e := briefsB.Put([]byte(scheduleKey), data); e != nil {
				return e
			}
		}

		cur.BriefedState = brief.State
		r.BriefedState = brief.State
		if data, e := json.Marshal(cur); e != nil {
			return e
		} else if e := runsB.Put([]byte(cur.ID), data); e != nil {
			return e
		}

		if suppress {
			return nil
		}

		seq, e := msgsB.NextSequence()
		if e != nil {
			return e
		}
		entry := Entry{
			ID:    fmt.Sprintf("%016d", seq),
			Role:  "event",
			Text:  text,
			At:    now(),
			RunID: cur.ID,
			Brief: &brief,
		}
		data, e := json.Marshal(entry)
		if e != nil {
			return e
		}
		if e := msgsB.Put([]byte(entry.ID), data); e != nil {
			return e
		}
		emitted = true
		return nil
	})
	return emitted, err
}
