package main

import (
	"context"
	"errors"
	view "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"
)

const title = "Fleet · 私人工作台"

var user = windows.NewLazySystemDLL("user32.dll")
var shell = windows.NewLazySystemDLL("shell32.dll")
var trayNotify = shell.NewProc("Shell_NotifyIconW")

// Retain the few immutable captions used at the native API boundary.
var captions = map[string]*uint16{}
var captionMu sync.Mutex

func ptr(s string) uintptr {
	captionMu.Lock()
	defer captionMu.Unlock()
	if captions[s] == nil {
		captions[s], _ = windows.UTF16PtrFromString(s)
	}
	return uintptr(unsafe.Pointer(captions[s]))
}
func quiet(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &windows.SysProcAttr{}
	}
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
func alert(s string)              { user.NewProc("MessageBoxW").Call(0, ptr(s), ptr(title), 0x40) }
func appDir() string              { return filepath.Join(os.Getenv("LOCALAPPDATA"), "iis", "Fleet") }
func openFolder(dir string) error { return exec.Command("explorer.exe", dir).Start() }
func protect(data []byte, save bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var e error
	if save {
		e = windows.CryptProtectData(&in, nil, nil, 0, nil, 1, &out)
	} else {
		e = windows.CryptUnprotectData(&in, nil, nil, 0, nil, 1, &out)
	}
	runtime.KeepAlive(data)
	if e != nil {
		return nil, e
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte{}, unsafe.Slice(out.Data, int(out.Size))...), nil
}
func setStartup(v bool) error {
	k, _, e := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if e != nil {
		return e
	}
	defer k.Close()
	if v {
		path, e := os.Executable()
		if e != nil {
			return e
		}
		return k.SetStringValue("iisFleet", "\""+path+"\" --background")
	}
	e = k.DeleteValue("iisFleet")
	if e == registry.ErrNotExist {
		return nil
	}
	return e
}
func reveal(h uintptr) {
	user.NewProc("ShowWindow").Call(h, 9)
	user.NewProc("SetForegroundWindow").Call(h)
}
func activateExisting() bool {
	h, _, _ := user.NewProc("FindWindowW").Call(ptr("webview"), ptr(title))
	if h != 0 {
		reveal(h)
		return true
	}
	return false
}

type notification struct {
	Size               uint32
	Hwnd               uintptr
	ID, Flags, Message uint32
	Icon               uintptr
	Tip                [128]uint16
	State, Mask        uint32
	Info               [256]uint16
	Version            uint32
	InfoTitle          [64]uint16
	InfoFlags          uint32
	GUID               windows.GUID
	Balloon            uintptr
}

func showApp(a *App, url string) {
	version, _ := webviewloader.GetInstalledVersion()
	if version == "" {
		alert("未检测到 Microsoft Edge WebView2 运行时。请安装后重新启动 Fleet。")
		return
	}
	sw, _, _ := user.NewProc("GetSystemMetrics").Call(0)
	sh, _, _ := user.NewProc("GetSystemMetrics").Call(1)
	w := view.NewWithOptions(view.WebViewOptions{DataPath: filepath.Join(a.dir, "WebView"), AutoFocus: true,
		WindowOptions: view.WindowOptions{Title: title, Center: true, Width: min(1380, uint(sw)*91/100), Height: min(940, uint(sh)*88/100), IconId: 1}})
	if w == nil {
		alert("WebView2 初始化失败。")
		return
	}
	w.SetSize(820, 560, view.HintMin)
	hwnd := uintptr(w.Window())
	icon, _, _ := user.NewProc("SendMessageW").Call(hwnd, 0x7F, 1, 0)
	if icon == 0 {
		icon, _, _ = user.NewProc("GetClassLongPtrW").Call(hwnd, ^uintptr(13))
	}
	if icon == 0 {
		icon, _, _ = user.NewProc("LoadIconW").Call(0, 32512)
	}
	const callback = 0x8029
	item := notification{Hwnd: hwnd, ID: 1, Flags: 7, Message: callback, Icon: icon}
	item.Size = uint32(unsafe.Sizeof(item))
	tip, _ := windows.UTF16FromString(title)
	copy(item.Tip[:], tip)
	notify := func(op uintptr) bool {
		ret, _, _ := trayNotify.Call(op, uintptr(unsafe.Pointer(&item)))
		return ret != 0
	}
	restart, _, _ := user.NewProc("RegisterWindowMessageW").Call(ptr("TaskbarCreated"))
	var previous uintptr
	quitting := false
	added := false
	proc := windows.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		switch msg {
		case restart:
			added = notify(0)
			return 0
		case callback:
			switch lp {
			case 0x202, 0x203:
				reveal(h)
			case 0x205:
				menu, _, _ := user.NewProc("CreatePopupMenu").Call()
				user.NewProc("AppendMenuW").Call(menu, 0, 1, ptr("打开 Fleet"))
				user.NewProc("AppendMenuW").Call(menu, 0, 2, ptr("退出"))
				var pos struct{ X, Y int32 }
				user.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pos)))
				user.NewProc("SetForegroundWindow").Call(h)
				cmd, _, _ := user.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(pos.X), uintptr(pos.Y), 0, h, 0)
				user.NewProc("DestroyMenu").Call(menu)
				if cmd == 1 {
					reveal(h)
				} else if cmd == 2 {
					quitting = true
					w.Destroy()
				}
			}
			return 0
		case 0x10:
			if !quitting && added && a.settings().Tray {
				user.NewProc("ShowWindow").Call(h, 0)
				return 0
			}
		case 2:
			notify(2)
		}
		v, _, _ := user.NewProc("CallWindowProcW").Call(previous, h, msg, wp, lp)
		return v
	})
	previous, _, _ = user.NewProc("SetWindowLongPtrW").Call(hwnd, ^uintptr(3), proc)
	if previous != 0 {
		added = notify(0)
	}
	if added && len(os.Args) > 1 && os.Args[1] == "--background" {
		user.NewProc("ShowWindow").Call(hwnd, 0)
	}
	w.Navigate(url)
	w.Run()
	runtime.KeepAlive(item)
}

func browse() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole := windows.NewLazySystemDLL("ole32.dll")
	hr, _, _ := ole.NewProc("CoInitializeEx").Call(0, 2)
	if hr <= 1 {
		defer ole.NewProc("CoUninitialize").Call()
	}
	type browseInfo struct {
		Owner, Root      uintptr
		Display, Caption *uint16
		Flags            uint32
		Callback, Param  uintptr
		Image            int32
	}
	h, _, _ := user.NewProc("FindWindowW").Call(ptr("webview"), ptr(title))
	var display [260]uint16
	caption, _ := windows.UTF16PtrFromString("选择要交给 Agent 的项目目录")
	info := browseInfo{Owner: h, Display: &display[0], Caption: caption, Flags: 0x51}
	pid, _, _ := shell.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(info)
	if pid == 0 {
		return "", nil
	}
	defer ole.NewProc("CoTaskMemFree").Call(pid)
	var path [260]uint16
	ok, _, _ := shell.NewProc("SHGetPathFromIDListW").Call(pid, uintptr(unsafe.Pointer(&path[0])))
	if ok == 0 {
		return "", nil
	}
	return windows.UTF16ToString(path[:]), nil
}

// npm may expose only a .cmd shim. Text from the user travels over stdin.
func nativeCmd(bin string, args []string) (*exec.Cmd, error) {
	ext := strings.ToLower(filepath.Ext(bin))
	if ext != ".cmd" && ext != ".bat" {
		return exec.Command(bin, args...), nil
	}
	parts := []string{}
	for _, s := range append([]string{bin}, args...) {
		if strings.ContainsAny(s, "\r\n\x00\"&|<>^%!") {
			return nil, errors.New("路径包含启动脚本不支持的字符，请使用原生 exe")
		}
		parts = append(parts, "\""+s+"\"")
	}
	system, e := windows.GetSystemDirectory()
	if e != nil {
		return nil, e
	}
	c := exec.Command(filepath.Join(system, "cmd.exe"))
	c.SysProcAttr = &windows.SysProcAttr{CmdLine: "cmd.exe /D /V:OFF /S /C \"" + strings.Join(parts, " ") + "\""}
	return c, nil
}

type windowsJobOps struct {
	createJob    func() (windows.Handle, error)
	configureJob func(job windows.Handle) error
	openProcess  func(pid uint32) (windows.Handle, error)
	assignToJob  func(job, proc windows.Handle) error
	exitCode     func(proc windows.Handle) (uint32, error)
	terminateJob func(job windows.Handle, code uint32) error
	terminateOne func(proc windows.Handle, code uint32) error
	closeHandle  func(h windows.Handle) error
}

const winStillActive uint32 = 259

var defaultWindowsJobOps = windowsJobOps{
	createJob: func() (windows.Handle, error) {
		return windows.CreateJobObject(nil, nil)
	},
	configureJob: func(job windows.Handle) error {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err := windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		)
		return err
	},
	openProcess: func(pid uint32) (windows.Handle, error) {
		return windows.OpenProcess(
			windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION,
			false,
			pid,
		)
	},
	assignToJob:  windows.AssignProcessToJobObject,
	exitCode: func(proc windows.Handle) (uint32, error) {
		var code uint32
		err := windows.GetExitCodeProcess(proc, &code)
		return code, err
	},
	terminateJob: windows.TerminateJobObject,
	terminateOne: windows.TerminateProcess,
	closeHandle:  windows.CloseHandle,
}

func runManagedCmd(ctx context.Context, cmd *exec.Cmd) error {
	return runManagedCmdWithOps(ctx, cmd, defaultWindowsJobOps)
}

func runManagedCmdWithOps(ctx context.Context, cmd *exec.Cmd, ops windowsJobOps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	job, err := ops.createJob()
	if err != nil {
		return &processScopeError{reason: "无法创建本机任务隔离作业对象", cause: err}
	}
	if err := ops.configureJob(job); err != nil {
		_ = ops.closeHandle(job)
		return &processScopeError{reason: "无法配置本机任务隔离作业对象", cause: err}
	}
	defer func() {
		_ = ops.closeHandle(job)
	}()

	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		_ = cmd.Wait()
		return &processScopeError{reason: "无法确认本机任务进程归属：未获取到有效进程编号"}
	}

	// Go's os.Process keeps the process handle open until cmd.Wait() returns,
	// so cmd.Process.Pid cannot be reused by Windows before cmd.Wait().
	procHandle, err := ops.openProcess(uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return &processScopeError{reason: "无法打开本机任务进程句柄以绑定作业对象", cause: err}
	}

	assigned := true
	if assignErr := ops.assignToJob(job, procHandle); assignErr != nil {
		code, codeErr := ops.exitCode(procHandle)
		if codeErr == nil && code != winStillActive {
			// Process already exited before assignment; proceed to Wait cleanly.
			assigned = false
		} else {
			_ = ops.terminateOne(procHandle, 1)
			_ = ops.closeHandle(procHandle)
			_ = cmd.Wait()
			return &processScopeError{reason: "无法将本机任务绑定到隔离作业对象", cause: assignErr}
		}
	}
	_ = ops.closeHandle(procHandle)

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err := <-waitCh:
		return err
	case <-ctx.Done():
		if assigned {
			if termErr := ops.terminateJob(job, 1); termErr != nil {
				<-waitCh
				return &processScopeError{reason: "终止本机任务作业对象失败", cause: termErr}
			}
		}
		<-waitCh
		return ctx.Err()
	}
}
