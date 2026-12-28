package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (a *App) persist(r *Run) { r.Updated = now(); a.save("runs", r.ID, r) }
func allRemote(r Run) bool {
	for _, s := range r.Steps {
		if s.Node == "local" {
			return false
		}
	}
	return true
}
func status(rows map[string]Result) string {
	st := "success"
	waiting := false
	active := false
	unknown := false
	if len(rows) == 0 {
		return "uncertain"
	}
	for _, v := range rows {
		switch v.State {
		case "queued":
			waiting = true
		case "running", "sending":
			active = true
		case "uncertain":
			unknown = true
		case "failed", "blocked", "timeout":
			if st != "uncertain" {
				st = "failed"
			}
		case "cancelled":
			if st == "success" {
				st = "cancelled"
			}
		case "success":
		default:
			unknown = true
		}
	}
	if active {
		return "running"
	}
	if unknown {
		return "uncertain"
	}
	if waiting {
		return "running"
	}
	return st
}
func (a *App) start(r Run) (string, error) {
	if e := checkRun(&r); e != nil {
		return "", e
	}
	if r.Title == "" {
		r.Title = "新任务"
	}
	a.guard.Lock()
	defer a.guard.Unlock()
	r.Alias = a.settings().Alias
	projectPaths := map[string]string{}
	for _, s := range r.Steps {
		if s.Node == "local" && s.Action != "health" {
			cwd, e := a.directory(s)
			if e != nil {
				return "", e
			}
			if s.Project != "" && s.Project != "desk" {
				projectPaths[s.Project] = cwd
			}
		}
		if s.Node != "local" && r.Alias == "" {
			return "", errors.New("请先配置控制端连接")
		}
	}
	if len(projectPaths) > 0 {
		r.ProjectPaths = projectPaths
	} else {
		r.ProjectPaths = nil
	}
	if a.quit.Err() != nil {
		return "", errors.New("正在退出")
	}
	if !keyRE.MatchString(r.ID) {
		return "", errors.New("提交编号不正确")
	}
	var old Run
	if a.load("runs", r.ID, &old) {
		if string(plan(old.Steps)) != string(plan(r.Steps)) {
			return "", errors.New("此编号已使用，请新建任务")
		}
		return r.ID, nil
	}
	r.Remote = ""
	r.RetryOf = ""
	r.RetryFingerprint = ""
	r.State = "running"
	r.Error = ""
	r.At = now()
	r.Updated = r.At
	r.Results = map[string]Result{}
	for _, s := range r.Steps {
		r.Results[s.Name] = Result{State: "queued", Node: s.Node, Agent: s.Agent}
	}
	if e := a.save("runs", r.ID, r); e != nil {
		return "", e
	}
	a.spawn(r, false)
	return r.ID, nil
}
func (a *App) spawn(r Run, resume bool) {
	ctx, cancel := context.WithCancel(a.quit)
	a.workers[r.ID] = cancel
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer func() {
			a.clearRunProgress(r.ID)
			cancel()
			a.guard.Lock()
			delete(a.workers, r.ID)
			a.guard.Unlock()
		}()
		r.State = "running"
		r.Error = ""
		a.persist(&r)
		var err error
		if allRemote(r) {
			err = a.remoteJob(ctx, &r, r.Steps, r.ID, resume)
		} else {
			err = a.mixed(ctx, &r)
		}
		if err != nil {
			r.Error = err.Error()
			r.State = "uncertain"
			if errors.Is(err, context.Canceled) && r.Remote == "" && !allRemote(r) {
				r.State = "cancelled"
			}
		} else {
			r.State = normalizeRunState(status(r.Results))
		}
		a.clearRunProgress(r.ID)
		a.guard.Lock()
		delete(a.workers, r.ID)
		a.guard.Unlock()
		a.recordRunBrief(&r)
	}()
}
func (a *App) remoteJob(ctx context.Context, r *Run, steps []Step, key string, resume bool) error {
	var recv Receipt
	if resume {
		if r.Remote == "" {
			if e := a.rpc(ctx, r.Alias, M{"op": "lookup", "key": key}, &recv); e != nil {
				return e
			}
			r.Remote = recv.Run
		}
		if e := a.rpc(ctx, r.Alias, M{"op": "resume", "key": r.Remote}, &recv); e != nil {
			return e
		}
	} else {
		if e := a.rpc(ctx, r.Alias, M{"op": "submit", "key": key, "plan": plan(steps)}, &recv); e != nil {
			// Never submit again when the acknowledgement is lost.
			if a.quit.Err() != nil {
				return e
			}
			if x := a.rpc(a.quit, r.Alias, M{"op": "lookup", "key": key}, &recv); x != nil {
				return errors.New("提交回执未知，请核对控制端，未重新派发")
			}
		}
		r.Remote = recv.Run
	}
	if !keyRE.MatchString(r.Remote) {
		return errors.New("无效的远端回执编号")
	}
	a.persist(r)
	misses := 0
	cancelSent := false
	for i := 0; ; i++ {
		if a.quit.Err() != nil {
			return errors.New("客户端已退出，需核对远端回执")
		}
		op := "show"
		if ctx.Err() != nil && !cancelSent {
			op = "cancel"
		}
		var v Receipt
		e := a.rpc(a.quit, r.Alias, M{"op": op, "key": r.Remote}, &v)
		if e != nil || v.Run != r.Remote || len(v.Steps) != len(steps) {
			misses++
			if misses >= 3 {
				return errors.New("暂时无法取得远端回执，请稍后核对")
			}
		} else {
			if op == "cancel" {
				cancelSent = true
			}
			misses = 0
			for _, s := range steps {
				x, ok := v.Steps[s.Name]
				if !ok {
					return errors.New("缺少步骤回执")
				}
				r.Results[s.Name] = x
			}
			a.persist(r)
			st := status(v.Steps)
			if st == "uncertain" && i > 1 {
				return errors.New("节点结果未知，请核对远端")
			}
			if st != "running" && st != "uncertain" {
				return nil
			}
			if cancelSent && i > 40 {
				return errors.New("取消已请求，仍需核对结果")
			}
		}
		d := time.Second * time.Duration(min(12, 1+i))
		if cancelSent {
			d = 2 * time.Second
		}
		wait := ctx.Done()
		if cancelSent {
			wait = a.quit.Done()
		}
		select {
		case <-time.After(d):
		case <-wait:
		}
	}
}

// Mixed runs are supervised on the desktop. Each remote step receives a distinct receipt.
func (a *App) mixed(ctx context.Context, r *Run) error {
	for i, s := range r.Steps {
		r.Remote = ""
		if prev, ok := r.Results[s.Name]; ok && prev.State == "success" && prev.ReusedFrom != "" {
			continue
		}
		if ctx.Err() != nil {
			r.Results[s.Name] = Result{State: "cancelled", Node: s.Node, Agent: s.Agent}
			continue
		}
		blocked := false
		for _, p := range append(append([]string{}, s.After...), s.Include...) {
			if r.Results[p].State != "success" {
				blocked = true
			}
		}
		if blocked {
			r.Results[s.Name] = Result{State: "blocked", Node: s.Node, Agent: s.Agent}
			continue
		}
		for _, p := range s.Include {
			b, _ := json.Marshal(M{"source": p, "data": r.Results[p].Output})
			s.Prompt += "\n\n" + string(b)
		}
		s.After = nil
		s.Include = nil
		v := Result{State: "running", Node: s.Node, Agent: s.Agent, Started: time.Now().Unix(), ExecID: id()}
		var resolvedWorkdir string
		var workdirErr error
		if s.Node == "local" && s.Action != "health" {
			resolvedWorkdir, workdirErr = a.directory(s)
			if workdirErr == nil && s.Project != "" && s.Project != "desk" {
				if expectedPath, ok := r.ProjectPaths[s.Project]; ok && expectedPath != "" && resolvedWorkdir != expectedPath {
					workdirErr = errors.New("项目目录已发生变化，已中止执行")
				}
			}
			if workdirErr == nil {
				v.Workdir = resolvedWorkdir
			}
		}
		r.Results[s.Name] = v
		if s.Node == "local" && s.Action != "health" {
			a.startStepProgress(r.ID, s.Name, s.Node, s.Agent)
		} else {
			a.clearRunProgress(r.ID)
		}
		a.persist(r)
		if workdirErr != nil {
			a.clearRunProgress(r.ID)
			v.State = "failed"
			v.Output = workdirErr.Error()
		} else if len([]rune(s.Prompt)) > 32768 {
			a.clearRunProgress(r.ID)
			v.State = "failed"
			v.Output = "上游结果超过 32768 字符"
		} else if s.Node == "local" {
			var onActivity func(int)
			if s.Action != "health" {
				stepName := s.Name
				runID := r.ID
				onActivity = func(int) {
					a.recordStepOutput(runID, stepName)
				}
			}
			text, e := a.callLocalWithActivity(ctx, s, onActivity)
			a.clearRunProgress(r.ID)
			v.Output = text
			v.State = "success"
			if e != nil {
				v.Output = e.Error()
				v.State = "failed"
				if ctx.Err() != nil {
					v.State = "cancelled"
				} else if errors.Is(e, context.DeadlineExceeded) {
					v.State = "timeout"
				}
			}
		} else {
			key := fmt.Sprintf("%s%02x", r.ID[:30], i)
			if e := a.remoteJob(ctx, r, []Step{s}, key, false); e != nil {
				return e
			}
			continue
		}
		v.Checked = time.Now().Unix()
		r.Results[s.Name] = v
		a.persist(r)
	}
	return nil
}
func (a *App) control(key, op string) error {
	a.guard.Lock()
	defer a.guard.Unlock()
	var r Run
	if !a.load("runs", key, &r) {
		return errors.New("任务不存在")
	}
	if cancel, ok := a.workers[key]; ok {
		if op == "cancel" {
			cancel()
			return nil
		}
		return errors.New("任务仍在运行")
	}
	if op == "delete" && r.State != "running" && r.State != "uncertain" {
		return a.del("runs", key)
	}
	if r.State != "uncertain" || !allRemote(r) || a.quit.Err() != nil {
		return errors.New("此任务需要在远端记录中核对，不能自动重派")
	}
	if r.Alias != a.settings().Alias {
		return errors.New("请恢复原控制端连接")
	}
	if op != "resume" {
		return errors.New("请先核对远端状态")
	}
	a.spawn(r, true)
	return nil
}
func summary(a *App) string {
	nodes := M{}
	a.load("config", "nodes", &nodes)
	nodes["local"] = localNode()
	var stamp int64
	a.load("config", "synced", &stamp)
	var rows []string
	for _, r := range entries[Run](a, "runs") {
		rows = append(rows, briefTitle(r)+" "+r.State)
	}
	if len(rows) > 8 {
		rows = rows[len(rows)-8:]
	}
	data, _ := json.Marshal(nodes)
	return "节点快照（未同步时仅本机）\n" + string(data) + "\n同步时间戳：" + fmt.Sprint(stamp) + "\n任务：" + strings.Join(rows, "、")
}
