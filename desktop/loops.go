package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Loop struct {
	ID, Title, State, RunID, Reason string
	Done, Total, Every              int
	At, Next                        int64
	Carry                           bool
}

func (a *App) loopSnapshot(steps []Step) []byte {
	type projState struct {
		Exists  bool
		Project Project
	}
	type snap struct {
		UsesRemote bool
		Alias      string
		Projects   map[string]projState
	}
	s := snap{Projects: map[string]projState{}}
	for _, st := range steps {
		if st.Node != "local" {
			s.UsesRemote = true
		} else if st.Project != "" && st.Project != "desk" {
			if _, seen := s.Projects[st.Project]; !seen {
				var p Project
				ok := a.load("projects", st.Project, &p)
				s.Projects[st.Project] = projState{Exists: ok, Project: p}
			}
		}
	}
	if s.UsesRemote {
		s.Alias = a.settings().Alias
	}
	b, _ := json.Marshal(s)
	return b
}

func (a *App) queueLoop(r Run, rounds, minutes int, carry bool) (string, error) {
	if e := checkRun(&r); e != nil {
		return "", e
	}
	if !keyRE.MatchString(r.ID) || rounds < 2 || rounds > 32 || minutes < 1 || minutes > 1440 {
		return "", errors.New("循环可设 2 到 32 轮，每轮间隔 1 到 1440 分钟")
	}
	if carry && r.Steps[0].Action != "ask" {
		return "", errors.New("接力模式的第一步需为 Agent 提问")
	}
	for _, s := range r.Steps {
		if s.Mode == "edit" {
			return "", errors.New("循环任务只开放分析和检查。编辑任务请逐次确认")
		}
		if s.Node != "local" && a.settings().Alias == "" {
			return "", errors.New("请先设置控制端")
		}
	}
	a.guard.Lock()
	defer a.guard.Unlock()
	if a.quit.Err() != nil {
		return "", errors.New("正在退出")
	}
	var prior Loop
	if a.load("loops", r.ID, &prior) {
		return prior.ID, nil
	}
	l := Loop{ID: r.ID, Title: r.Title, State: "running", Total: rounds, Every: minutes, At: now(), Carry: carry}
	if e := a.save("loops", l.ID, l); e != nil {
		return "", e
	}
	ctx, cancel := context.WithCancel(a.quit)
	a.loops[l.ID] = cancel
	a.loopProjects[l.ID] = localProjects(r.Steps)
	a.wg.Add(1)
	profile := a.loopSnapshot(r.Steps)
	unit := a.loopUnit
	if unit <= 0 {
		unit = time.Minute
	}
	poll := a.loopPoll
	if poll <= 0 {
		poll = time.Second
	}
	go func() {
		defer a.wg.Done()
		defer func() {
			cancel()
			a.guard.Lock()
			delete(a.loops, l.ID)
			delete(a.loopProjects, l.ID)
			a.guard.Unlock()
		}()
		var output string
		finish := func(state, why string) { l.Next = 0; l.State = state; l.Reason = why; a.save("loops", l.ID, l) }
		for l.Done < l.Total {
			if ctx.Err() != nil {
				finish("cancelled", "已停止后续轮次")
				return
			}
			current := a.loopSnapshot(r.Steps)
			if string(profile) != string(current) {
				finish("blocked", "配置已变更，请重新检查流程")
				return
			}
			run := Run{ID: id(), Title: fmt.Sprintf("%s · 第 %d/%d 轮", cut(r.Title, 75), l.Done+1, l.Total), Steps: append([]Step{}, r.Steps...), LoopID: l.ID}
			if l.Carry && l.Done > 0 {
				data, _ := json.Marshal(M{"previous_result": output})
				run.Steps[0].Prompt += "\n\n" + string(data)
			}
			l.RunID = run.ID
			l.Next = 0
			l.State = "running"
			if e := a.save("loops", l.ID, l); e != nil {
				return
			}
			if ctx.Err() != nil {
				finish("cancelled", "已停止后续轮次")
				return
			}
			if _, e := a.start(run); e != nil {
				finish("failed", e.Error())
				return
			}
			var done Run
			for {
				if ctx.Err() != nil {
					finish("cancelled", "已停止后续轮次，已发出的任务请单独查看")
					return
				}
				if !a.load("runs", run.ID, &done) {
					finish("uncertain", "缺少任务回执")
					return
				}
				if done.State != "running" {
					break
				}
				select {
				case <-ctx.Done():
				case <-time.After(poll):
				}
			}
			if done.State != "success" {
				finish("blocked", "本轮未成功，后续轮次已停止")
				return
			}
			l.Done++
			if l.Done == l.Total {
				finish("success", "")
				return
			}
			output = done.Results[run.Steps[len(run.Steps)-1].Name].Output
			l.Next = now() + int64(l.Every)*unit.Milliseconds()
			l.State = "queued"
			if e := a.save("loops", l.ID, l); e != nil {
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(l.Every) * unit):
			}
		}
	}()
	return l.ID, nil
}
func (a *App) endLoop(id string) error {
	a.guard.Lock()
	defer a.guard.Unlock()
	if c, ok := a.loops[id]; ok {
		c()
		return nil
	}
	return errors.New("该循环已经停止")
}
