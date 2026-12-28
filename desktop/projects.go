package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type Project struct {
	Name, Path string
	Edit       bool
	Revision   int64 `json:",omitempty"`
}

type RelinkExpect struct {
	OldPath  string
	OldEdit  bool
	Revision int64
}

type RelinkPreview struct {
	Name, OldPath, NewPath string
	OldEdit, NewEdit       bool
	Revision               int64
}

func projectPath(raw string) (string, error) {
	p := filepath.Clean(strings.Trim(strings.TrimSpace(raw), "\""))
	if !filepath.IsAbs(p) || strings.HasPrefix(p, `\\`) {
		return "", errors.New("请选择本机现有的项目目录")
	}
	real, e := filepath.EvalSymlinks(p)
	if e != nil || strings.HasPrefix(real, `\\`) {
		return "", errors.New("无法定位该目录")
	}
	info, e := os.Stat(real)
	if e != nil || !info.IsDir() || filepath.Dir(real) == real {
		return "", errors.New("项目必须是独立目录，不能使用磁盘根目录")
	}
	home, _ := os.UserHomeDir()
	if strings.EqualFold(real, home) {
		return "", errors.New("请勿将整个用户目录作为项目")
	}
	return real, nil
}
func isSameOrSubdir(target, base string) bool {
	if base == "" {
		return false
	}
	t := strings.ToLower(filepath.Clean(target))
	b := strings.ToLower(filepath.Clean(base))
	return t == b || strings.HasPrefix(t, b+string(os.PathSeparator))
}
func (a *App) validateProjectDir(raw string) (string, error) {
	real, e := projectPath(raw)
	if e != nil {
		return "", e
	}
	if isSameOrSubdir(real, a.dir) {
		return "", errors.New("不能将 Fleet 数据目录设为项目")
	}
	if realAppDir, err := filepath.EvalSymlinks(a.dir); err == nil && isSameOrSubdir(real, realAppDir) {
		return "", errors.New("不能将 Fleet 数据目录设为项目")
	}
	return real, nil
}
func localProjects(steps []Step) map[string]bool {
	out := map[string]bool{}
	for _, s := range steps {
		if s.Node == "local" && s.Project != "" {
			out[s.Project] = true
		}
	}
	return out
}
func stepsUseLocalProject(steps []Step, name string) bool {
	for _, s := range steps {
		if s.Node == "local" && s.Project == name {
			return true
		}
	}
	return false
}

// projectBusy must be called while holding a.guard.
func (a *App) projectBusy(name string) bool {
	for wid := range a.workers {
		var r Run
		if !a.load("runs", wid, &r) || stepsUseLocalProject(r.Steps, name) {
			return true
		}
	}
	for lid := range a.loops {
		projs, ok := a.loopProjects[lid]
		if !ok || projs[name] {
			return true
		}
	}
	return false
}
func (a *App) project(p Project, remove bool) error {
	a.guard.Lock()
	defer a.guard.Unlock()
	if p.Name == "desk" || !nameRE.MatchString(p.Name) {
		return errors.New("项目代号请用字母或数字开头，可含短横线、下划线和点，保留名 desk 不可用")
	}
	if a.projectBusy(p.Name) {
		return errors.New("该项目有正在运行或已排队待执行的任务，请等待结束或取消后再修改")
	}
	if remove {
		return a.del("projects", p.Name)
	}
	real, e := a.validateProjectDir(p.Path)
	if e != nil {
		return e
	}
	var existing Project
	hasExisting := a.load("projects", p.Name, &existing)
	for _, row := range entries[Project](a, "projects") {
		if strings.EqualFold(row.Name, p.Name) && row.Name != p.Name {
			return errors.New("该代号已存在")
		}
		if row.Name == p.Name && !strings.EqualFold(real, row.Path) {
			return errors.New("该代号已关联其他目录，请使用新代号")
		}
	}
	p.Path = real
	if hasExisting {
		p.Revision = existing.Revision + 1
	} else {
		p.Revision = 1
	}
	return a.save("projects", p.Name, p)
}
func (a *App) validateRelinkLocked(p Project) (Project, string, error) {
	if p.Name == "desk" || !nameRE.MatchString(p.Name) {
		return Project{}, "", errors.New("项目代号请用字母或数字开头，可含短横线、下划线和点，保留名 desk 不可用")
	}
	var existing Project
	if !a.load("projects", p.Name, &existing) {
		return Project{}, "", errors.New("项目不存在")
	}
	if a.projectBusy(existing.Name) {
		return Project{}, "", errors.New("该项目有正在运行或已排队待执行的任务，请等待结束或取消后再重新关联目录")
	}
	real, e := a.validateProjectDir(p.Path)
	if e != nil {
		return Project{}, "", e
	}
	return existing, real, nil
}
func (a *App) previewRelink(p Project) (RelinkPreview, error) {
	a.guard.Lock()
	defer a.guard.Unlock()
	existing, real, e := a.validateRelinkLocked(p)
	if e != nil {
		return RelinkPreview{}, e
	}
	return RelinkPreview{
		Name:     existing.Name,
		OldPath:  existing.Path,
		NewPath:  real,
		OldEdit:  existing.Edit,
		NewEdit:  p.Edit,
		Revision: existing.Revision,
	}, nil
}
func (a *App) relinkProject(p Project, expected RelinkExpect) error {
	a.guard.Lock()
	defer a.guard.Unlock()
	existing, real, e := a.validateRelinkLocked(p)
	if e != nil {
		return e
	}
	if expected.OldPath == "" || expected.OldPath != existing.Path || expected.OldEdit != existing.Edit || expected.Revision != existing.Revision {
		return errors.New("该项目配置已变更，当前预览已失效，请重新预览后再确认")
	}
	// Never silently transfer write permission from the previous directory:
	// always apply the explicit Edit choice (defaulting to false / read-only).
	updated := Project{
		Name:     existing.Name,
		Path:     real,
		Edit:     p.Edit,
		Revision: existing.Revision + 1,
	}
	return a.save("projects", existing.Name, updated)
}
func (a *App) directory(s Step) (string, error) {
	if s.Project == "" || s.Project == "desk" {
		if s.Mode == "edit" {
			return "", errors.New("默认目录不支持编辑")
		}
		path := filepath.Join(a.dir, "desk")
		return path, os.MkdirAll(path, 0700)
	}
	var p Project
	if !a.load("projects", s.Project, &p) || (!p.Edit && s.Mode == "edit") {
		return "", errors.New("该本机项目不可用或未授权编辑")
	}
	real, e := projectPath(p.Path)
	if e != nil || real != p.Path {
		return "", errors.New("目录发生变化，请在节点页重新确认")
	}
	return real, nil
}
func (a *App) localInfo() M {
	m := localNode()
	names := []string{"desk"}
	editable := M{"desk": false}
	for _, p := range entries[Project](a, "projects") {
		names = append(names, p.Name)
		editable[p.Name] = p.Edit
	}
	m["projects"] = names
	m["editable"] = editable
	return m
}
