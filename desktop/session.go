package main

import (
	"fmt"
	"strings"
)

type activeWorkSummary struct {
	Chat  bool
	Jobs  int
	Loops int
}

func (s activeWorkSummary) Active() bool {
	return s.Chat || s.Jobs > 0 || s.Loops > 0
}

func (s activeWorkSummary) confirmQuitPrompt() string {
	var parts []string
	if s.Jobs > 0 {
		parts = append(parts, fmt.Sprintf("%d 个运行中任务", s.Jobs))
	}
	if s.Loops > 0 {
		parts = append(parts, fmt.Sprintf("%d 个执行中循环", s.Loops))
	}
	if s.Chat {
		parts = append(parts, "正在进行的对话回复")
	}
	if len(parts) == 0 {
		return "确定要退出 Fleet 吗？选择「否」将保持运行。"
	}
	return fmt.Sprintf("当前仍有%s正在运行，退出将中断它们。确定要退出 Fleet 吗？\n\n选择「否」将保持窗口打开并继续运行。", strings.Join(parts, "、"))
}

// activeWork reports whether Fleet currently has an in-flight chat reply,
// running job worker, or actively executing loop round.
// Idle configured schedules (such as queued loops waiting for their next
// interval) and completed records are not counted as active runs.
func (a *App) activeWork() activeWorkSummary {
	if a == nil {
		return activeWorkSummary{}
	}
	a.guard.Lock()
	chat := a.chat != nil
	workerIDs := make(map[string]struct{}, len(a.workers))
	for wid := range a.workers {
		workerIDs[wid] = struct{}{}
	}
	loopIDs := make([]string, 0, len(a.loops))
	for lid := range a.loops {
		loopIDs = append(loopIDs, lid)
	}
	a.guard.Unlock()

	runningLoops := 0
	for _, lid := range loopIDs {
		var l Loop
		if a.load("loops", lid, &l) && l.State == "running" {
			runningLoops++
			if l.RunID != "" {
				delete(workerIDs, l.RunID)
			}
		}
	}
	return activeWorkSummary{
		Chat:  chat,
		Jobs:  len(workerIDs),
		Loops: runningLoops,
	}
}
