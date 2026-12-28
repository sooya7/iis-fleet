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
func (a *App) project(p Project, remove bool) error {
	a.guard.Lock()
	defer a.guard.Unlock()
	if len(a.workers) > 0 {
		return errors.New("请在当前任务结束后修改项目")
	}
	if p.Name == "desk" || !nameRE.MatchString(p.Name) {
		return errors.New("项目代号请用字母或数字开头，可含短横线、下划线和点，保留名 desk 不可用")
	}
	if remove {
		return a.del("projects", p.Name)
	}
	real, e := projectPath(p.Path)
	if e != nil {
		return e
	}
	if strings.EqualFold(real, a.dir) || strings.HasPrefix(strings.ToLower(real), strings.ToLower(a.dir)+string(os.PathSeparator)) {
		return errors.New("不能将 Fleet 数据目录设为项目")
	}
	for _, row := range entries[Project](a, "projects") {
		if strings.EqualFold(row.Name, p.Name) && row.Name != p.Name {
			return errors.New("该代号已存在")
		}
		if row.Name == p.Name && !strings.EqualFold(real, row.Path) {
			return errors.New("该代号已关联其他目录，请使用新代号")
		}
	}
	p.Path = real
	return a.save("projects", p.Name, p)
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
