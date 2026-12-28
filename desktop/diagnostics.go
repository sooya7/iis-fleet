package main

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"strings"
	"time"
)

type Diagnostic struct{ Name, Status, Detail string }

func (a *App) diagnose(ctx context.Context) []Diagnostic {
	rows := []Diagnostic{}
	add := func(name, status, detail string) { rows = append(rows, Diagnostic{name, status, detail}) }
	add("桌面核心", "success", runtime.GOOS+" · "+runtime.GOARCH+" · "+runtime.Version())
	probe := id()
	var readback string
	if a.save("config", "diagnostic", probe) == nil && a.load("config", "diagnostic", &readback) && readback == probe {
		add("本机数据库", "success", "已完成写入与读取校验")
	} else {
		add("本机数据库", "failed", "读写异常，请检查数据目录或磁盘空间")
	}
	a.del("config", "diagnostic")
	if runtime.GOOS == "windows" {
		cipher, e := protect([]byte(probe), true)
		plain, err := protect(cipher, false)
		if e == nil && err == nil && bytes.Equal(plain, []byte(probe)) {
			add("密钥保护", "success", "当前 Windows 账号可以保存并读取接口密钥")
		} else {
			add("密钥保护", "failed", "当前账号无法使用 DPAPI")
		}
	}
	if localNode()["ssh"].(bool) {
		add("OpenSSH", "success", "已找到 ssh 客户端")
	} else {
		add("OpenSSH", "未安装", "仅影响远程调度")
	}
	rowsOut := make(chan Diagnostic, len(native))
	for _, name := range native {
		go func(name string) {
			row := Diagnostic{Name: name, Status: "未检测到", Detail: "检查 PATH 或安装目录"}
			if path := findCLI(name); path != "" {
				row.Detail = path
				row.Status = "已找到"
				timeout, stop := context.WithTimeout(ctx, 8*time.Second)
				defer stop()
				if cmd, e := nativeCmd(path, []string{"--version"}); e == nil {
					quiet(cmd)
					cmd.WaitDelay = 2 * time.Second
					cmd.Dir = a.dir
					cmd.Env = os.Environ()
					out := &limited{max: 512}
					cmd.Stdout = out
					cmd.Stderr = out
					if runManagedCmd(timeout, cmd) == nil && strings.TrimSpace(out.String()) != "" {
						row.Status = "success"
						row.Detail = cut(strings.TrimSpace(out.String()), 100) + " · " + path
					} else {
						row.Status = "待检查"
						row.Detail = "版本命令未正常返回 · " + path
					}
				}
			}
			rowsOut <- row
		}(name)
	}
	for range native {
		rows = append(rows, <-rowsOut)
	}
	return rows
}
