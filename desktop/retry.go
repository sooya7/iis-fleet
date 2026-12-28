package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type RetryStepPreview struct {
	Name         string   `json:"name"`
	Action       string   `json:"action"`
	Node         string   `json:"node"`
	Agent        string   `json:"agent,omitempty"`
	Model        string   `json:"model,omitempty"`
	Project      string   `json:"project"`
	Workdir      string   `json:"workdir,omitempty"`
	Mode         string   `json:"mode"`
	Timeout      int      `json:"timeout"`
	After        []string `json:"after,omitempty"`
	Include      []string `json:"include,omitempty"`
	Decision     string   `json:"decision"`
	OrigState    string   `json:"origState"`
	OrigStarted  int64    `json:"origStarted,omitempty"`
	OrigChecked  int64    `json:"origChecked,omitempty"`
	ReceiptRunID string   `json:"receiptRunId,omitempty"`
}

type RetryPreview struct {
	SourceRunID string             `json:"sourceRunId"`
	SourceTitle string             `json:"sourceTitle"`
	SourceAt    int64              `json:"sourceAt"`
	Fingerprint string             `json:"fingerprint"`
	ReuseCount  int                `json:"reuseCount"`
	RerunCount  int                `json:"rerunCount"`
	Steps       []RetryStepPreview `json:"steps"`
}

type retryPlan struct {
	Source       Run
	Preview      RetryPreview
	Steps        []Step
	ProjectPaths map[string]string
	Reused       map[string]Result
}

func cloneSteps(steps []Step) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		c := s
		if len(s.After) > 0 {
			c.After = append([]string{}, s.After...)
		} else {
			c.After = nil
		}
		if len(s.Include) > 0 {
			c.Include = append([]string{}, s.Include...)
		} else {
			c.Include = nil
		}
		out[i] = c
	}
	return out
}

func retryTitle(title string) string {
	base := strings.TrimSpace(title)
	if base == "" {
		base = "新任务"
	}
	const suffix = " · 重试"
	if strings.HasSuffix(base, suffix) {
		return cut(base, 100)
	}
	return cut(base, 100-len([]rune(suffix))) + suffix
}

func isRetryableStepFailure(state string) bool {
	switch state {
	case "failed", "blocked", "timeout", "cancelled":
		return true
	default:
		return false
	}
}

func retryStateName(state string) string {
	switch state {
	case "running":
		return "执行中"
	case "queued":
		return "排队中"
	case "sending":
		return "派发中"
	case "uncertain":
		return "待核对"
	default:
		if state == "" {
			return "未知"
		}
		return state
	}
}

// buildRetryPlanLocked validates source run eligibility, receipts, dependencies,
// local project registration/path scope, and CLI availability strictly from
// persisted server-side state. Caller must hold a.guard.
func (a *App) buildRetryPlanLocked(sourceID string) (*retryPlan, error) {
	if !keyRE.MatchString(sourceID) {
		return nil, errors.New("原运行编号无效")
	}
	var src Run
	if !a.load("runs", sourceID, &src) {
		return nil, errors.New("原运行记录不存在")
	}
	if src.LoopID != "" {
		return nil, errors.New("循环任务暂不支持从失败步骤重试，请单独查看或新建流程")
	}
	if _, active := a.workers[src.ID]; active || src.State == "running" || src.State == "queued" || src.State == "sending" {
		return nil, errors.New("原任务仍在执行中，不能从失败步骤重试")
	}
	if src.State == "uncertain" {
		return nil, errors.New("原任务状态为待核对，结果不确定，第一阶段不支持从失败步骤重试，请人工核对后处理")
	}
	if src.State != "failed" && src.State != "cancelled" && src.State != "success" {
		return nil, fmt.Errorf("原任务状态异常（%s），无法安全重试", retryStateName(src.State))
	}
	if len(src.Steps) < 1 || len(src.Steps) > 64 {
		return nil, errors.New("原任务步骤定义不完整或已损坏，无法安全重试")
	}
	if src.Remote != "" {
		return nil, errors.New("原流程包含远端回执，第一阶段仅支持本机只读多步流程")
	}

	steps := cloneSteps(src.Steps)
	for i := range steps {
		s := &steps[i]
		if s.Node != "local" {
			return nil, errors.New("原流程包含远端节点步骤，第一阶段仅支持本机只读多步流程")
		}
		if s.Mode == "edit" {
			return nil, errors.New("原流程包含允许编辑的步骤，第一阶段仅支持本机只读多步流程，请人工确认后另行处理")
		}
		if s.Mode != "" && s.Mode != "plan" {
			return nil, fmt.Errorf("步骤 %s 包含不受支持的执行模式，无法安全重试", s.Name)
		}
		if s.Action == "" {
			s.Action = "ask"
		}
		if s.Action != "health" && strings.TrimSpace(s.Project) == "" {
			return nil, fmt.Errorf("步骤 %s 缺少原工作目录范围，禁止默默退回默认目录", s.Name)
		}
		if s.Mode == "" {
			s.Mode = "plan"
		}
	}

	checkCopy := Run{Title: src.Title, Steps: cloneSteps(steps)}
	if e := checkRun(&checkCopy); e != nil {
		return nil, fmt.Errorf("原流程定义或依赖关系不完整：%s", e.Error())
	}

	reused := map[string]Result{}
	stepDecisions := make([]string, len(steps))
	reuseCount := 0
	rerunCount := 0

	for i, s := range steps {
		res, ok := src.Results[s.Name]
		if !ok {
			return nil, fmt.Errorf("步骤 %s 缺少执行记录，无法确认结果，禁止重试", s.Name)
		}
		switch res.State {
		case "running", "queued", "sending":
			return nil, fmt.Errorf("步骤 %s 处于活动或未完成状态（%s），不能从失败步骤重试", s.Name, retryStateName(res.State))
		case "uncertain":
			return nil, fmt.Errorf("步骤 %s 状态不确定（待核对），第一阶段不支持重试，请人工核对", s.Name)
		case "success":
			if res.Node != "local" {
				return nil, fmt.Errorf("步骤 %s 的成功收据节点信息不完整或与本机不符，无法安全复用", s.Name)
			}
			if s.Action != "health" && res.Agent != s.Agent {
				return nil, fmt.Errorf("步骤 %s 的成功收据 Agent 信息与步骤定义不符，无法安全复用", s.Name)
			}
			if res.Started <= 0 || res.Checked <= 0 || res.Checked < res.Started {
				return nil, fmt.Errorf("步骤 %s 标记为已完成但缺少有效执行时间凭据，无法安全复用", s.Name)
			}
			if strings.TrimSpace(res.Output) == "" {
				return nil, fmt.Errorf("步骤 %s 标记为已完成但缺少有效输出收据，无法安全复用", s.Name)
			}
			for _, dep := range append(append([]string{}, s.After...), s.Include...) {
				if _, depOK := reused[dep]; !depOK {
					return nil, fmt.Errorf("步骤 %s 的上游依赖 %s 未确认成功，原记录依赖状态不一致，无法安全重试", s.Name, dep)
				}
			}
			reused[s.Name] = res
			stepDecisions[i] = "reuse"
			reuseCount++
		default:
			if !isRetryableStepFailure(res.State) {
				return nil, fmt.Errorf("步骤 %s 状态未知（%s），无法安全重试", s.Name, retryStateName(res.State))
			}
			stepDecisions[i] = "rerun"
			rerunCount++
		}
	}

	if rerunCount == 0 {
		return nil, errors.New("原任务所有步骤均已完成，无需从失败步骤重试")
	}
	if reuseCount == 0 {
		return nil, errors.New("原任务没有可复用的已完成步骤，请使用「复用流程」新建任务")
	}

	// Re-validate current local project registration, directory reachability,
	// original scope snapshot, and CLI availability. Never silently fall back to
	// desk/home/edit or substitute another Agent/Node.
	projectPaths := map[string]string{}
	projectSnaps := map[string]Project{}
	cliPaths := map[string]string{}
	previews := make([]RetryStepPreview, len(steps))

	for i, s := range steps {
		decision := stepDecisions[i]
		res := src.Results[s.Name]
		workdir := ""

		if s.Action != "health" {
			origPath := strings.TrimSpace(src.ProjectPaths[s.Project])
			origStepDir := strings.TrimSpace(res.Workdir)
			if origPath == "" {
				return nil, fmt.Errorf("原运行缺少步骤 %s（%s）的工作目录快照（可能来自旧版本记录），无法证实原目录范围，禁止从失败步骤重试，请新建任务或使用「复用流程」", s.Name, s.Project)
			}
			if decision == "reuse" && origStepDir == "" {
				return nil, fmt.Errorf("步骤 %s 缺少原工作目录执行记录，禁止凭当前配置回填，无法安全复用", s.Name)
			}
			if origStepDir != "" && origStepDir != origPath {
				return nil, fmt.Errorf("步骤 %s 的原工作目录记录与原运行目录快照不一致，已拒绝重试", s.Name)
			}

			if s.Project == "desk" {
				cwd, e := a.directory(s)
				if e != nil {
					return nil, fmt.Errorf("步骤 %s 的默认工作目录不可用：%s", s.Name, e.Error())
				}
				if cwd != origPath {
					return nil, errors.New("默认工作目录（desk）已变化，与原运行目录不一致，已拒绝重试")
				}
				if origStepDir != "" && cwd != origStepDir {
					return nil, fmt.Errorf("步骤 %s 原工作目录已变化，与当前默认目录不一致，已拒绝重试", s.Name)
				}
				workdir = cwd
				projectPaths["desk"] = cwd
			} else {
				var p Project
				if !a.load("projects", s.Project, &p) {
					return nil, fmt.Errorf("项目「%s」已移除或未授权，无法确认原工作目录范围，禁止退回默认目录", s.Project)
				}
				real, e := a.validateProjectDir(p.Path)
				if e != nil || real != p.Path {
					return nil, fmt.Errorf("项目「%s」目录不可达或已发生变化，请在节点页重新确认", s.Project)
				}
				if real != origPath {
					return nil, fmt.Errorf("项目「%s」已重新关联或移动到其他目录，与原运行目录不一致，已拒绝重试", s.Project)
				}
				if origStepDir != "" && real != origStepDir {
					return nil, fmt.Errorf("步骤 %s 原工作目录已变化，与当前项目目录不一致，已拒绝重试", s.Name)
				}
				workdir = real
				projectPaths[s.Project] = real
				projectSnaps[s.Project] = p
			}

			if decision == "rerun" {
				bin := findCLI(s.Agent)
				if bin == "" {
					return nil, fmt.Errorf("本机未找到步骤 %s 指定的 Agent（%s），禁止切换为其他 Agent", s.Name, s.Agent)
				}
				cliPaths[s.Agent] = bin
			}
		}

		receiptRunID := ""
		if decision == "reuse" {
			receiptRunID = res.ReusedFrom
			if receiptRunID == "" {
				receiptRunID = src.ID
			}
		}

		previews[i] = RetryStepPreview{
			Name:         s.Name,
			Action:       s.Action,
			Node:         s.Node,
			Agent:        s.Agent,
			Model:        s.Model,
			Project:      s.Project,
			Workdir:      workdir,
			Mode:         "plan",
			Timeout:      s.Timeout,
			After:        append([]string{}, s.After...),
			Include:      append([]string{}, s.Include...),
			Decision:     decision,
			OrigState:    res.State,
			OrigStarted:  res.Started,
			OrigChecked:  res.Checked,
			ReceiptRunID: receiptRunID,
		}
	}

	fingerprint := retryFingerprint(src, steps, reused, projectPaths, projectSnaps, cliPaths)
	if len(projectPaths) == 0 {
		projectPaths = nil
	}

	return &retryPlan{
		Source: src,
		Preview: RetryPreview{
			SourceRunID: src.ID,
			SourceTitle: src.Title,
			SourceAt:    src.At,
			Fingerprint: fingerprint,
			ReuseCount:  reuseCount,
			RerunCount:  rerunCount,
			Steps:       previews,
		},
		Steps:        steps,
		ProjectPaths: projectPaths,
		Reused:       reused,
	}, nil
}

func retryFingerprint(src Run, steps []Step, reused map[string]Result, projectPaths map[string]string, projectSnaps map[string]Project, cliPaths map[string]string) string {
	type reuseDigest struct {
		Name       string
		State      string
		Node       string
		Agent      string
		Workdir    string
		Started    int64
		Checked    int64
		ExecID     string
		ReusedFrom string
		OutputHash string
	}
	reusedList := make([]reuseDigest, 0, len(reused))
	for _, s := range steps {
		if r, ok := reused[s.Name]; ok {
			sum := sha256.Sum256([]byte(r.Output))
			reusedList = append(reusedList, reuseDigest{
				Name:       s.Name,
				State:      r.State,
				Node:       r.Node,
				Agent:      r.Agent,
				Workdir:    r.Workdir,
				Started:    r.Started,
				Checked:    r.Checked,
				ExecID:     r.ExecID,
				ReusedFrom: r.ReusedFrom,
				OutputHash: hex.EncodeToString(sum[:]),
			})
		}
	}
	pathKeys := make([]string, 0, len(projectPaths))
	for k := range projectPaths {
		pathKeys = append(pathKeys, k)
	}
	sort.Strings(pathKeys)
	pathList := make([]string, 0, len(pathKeys))
	for _, k := range pathKeys {
		pathList = append(pathList, k+"="+projectPaths[k])
	}
	projKeys := make([]string, 0, len(projectSnaps))
	for k := range projectSnaps {
		projKeys = append(projKeys, k)
	}
	sort.Strings(projKeys)
	projList := make([]Project, 0, len(projKeys))
	for _, k := range projKeys {
		projList = append(projList, projectSnaps[k])
	}
	cliKeys := make([]string, 0, len(cliPaths))
	for k := range cliPaths {
		cliKeys = append(cliKeys, k)
	}
	sort.Strings(cliKeys)
	cliList := make([]string, 0, len(cliKeys))
	for _, k := range cliKeys {
		cliList = append(cliList, k+"="+cliPaths[k])
	}

	payload := struct {
		SourceID      string
		SourceUpdated int64
		SourceState   string
		Steps         json.RawMessage
		Reused        []reuseDigest
		ProjectPaths  []string
		Projects      []Project
		CLIs          []string
	}{
		SourceID:      src.ID,
		SourceUpdated: src.Updated,
		SourceState:   src.State,
		Steps:         plan(steps),
		Reused:        reusedList,
		ProjectPaths:  pathList,
		Projects:      projList,
		CLIs:          cliList,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (a *App) previewRetry(sourceID string) (RetryPreview, error) {
	a.guard.Lock()
	defer a.guard.Unlock()
	p, e := a.buildRetryPlanLocked(sourceID)
	if e != nil {
		return RetryPreview{}, e
	}
	return p.Preview, nil
}

func (a *App) retryFailed(sourceID, newRunID, expectedFingerprint string) (string, error) {
	a.guard.Lock()
	defer a.guard.Unlock()
	if a.quit.Err() != nil {
		return "", errors.New("正在退出")
	}
	if !keyRE.MatchString(sourceID) {
		return "", errors.New("原运行编号无效")
	}
	if !keyRE.MatchString(newRunID) {
		return "", errors.New("重试提交编号不正确")
	}
	if newRunID == sourceID {
		return "", errors.New("新运行编号不能与原运行相同")
	}
	if strings.TrimSpace(expectedFingerprint) == "" {
		return "", errors.New("当前重试预览已失效，请重新预览后再确认")
	}

	var existing Run
	if a.load("runs", newRunID, &existing) {
		if existing.RetryOf == sourceID && existing.RetryFingerprint == expectedFingerprint {
			return existing.ID, nil
		}
		return "", errors.New("此提交编号已使用，请重新预览后再重试")
	}

	for wid := range a.workers {
		var active Run
		if a.load("runs", wid, &active) && active.RetryOf == sourceID {
			return "", errors.New("该任务已有正在执行的重试，请等待完成后再试")
		}
	}

	p, e := a.buildRetryPlanLocked(sourceID)
	if e != nil {
		return "", e
	}
	if p.Preview.Fingerprint != expectedFingerprint {
		return "", errors.New("当前重试预览已失效（任务记录、项目目录或权限已变更），请重新预览后再确认")
	}

	stamp := now()
	results := make(map[string]Result, len(p.Steps))
	for _, s := range p.Steps {
		if orig, ok := p.Reused[s.Name]; ok {
			copied := orig
			if copied.ReusedFrom == "" {
				copied.ReusedFrom = p.Source.ID
			}
			results[s.Name] = copied
		} else {
			results[s.Name] = Result{State: "queued", Node: s.Node, Agent: s.Agent}
		}
	}

	next := Run{
		ID:               newRunID,
		Title:            retryTitle(p.Source.Title),
		State:            "running",
		At:               stamp,
		Updated:          stamp,
		Steps:            p.Steps,
		Results:          results,
		RetryOf:          p.Source.ID,
		RetryFingerprint: p.Preview.Fingerprint,
		ProjectPaths:     p.ProjectPaths,
	}
	if e := a.save("runs", next.ID, next); e != nil {
		return "", e
	}
	a.spawn(next, false)
	return next.ID, nil
}
