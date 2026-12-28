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
	"time"
	"unsafe"
)

const title = "Fleet · 私人工作台"

var user = windows.NewLazySystemDLL("user32.dll")
var shell = windows.NewLazySystemDLL("shell32.dll")
var shcore = windows.NewLazySystemDLL("shcore.dll")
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
const (
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmMove            = 0x0003
	wmSize            = 0x0005
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmGetMinMaxInfo   = 0x0024
	wmLButtonUp       = 0x0202
	wmLButtonDblClk   = 0x0203
	wmRButtonUp       = 0x0205
	wmExitSizeMove    = 0x0232
	wmDpiChanged      = 0x02E0

	sizeRestored  = 0
	sizeMinimized = 1
	sizeMaximized = 2

	swHide          = 0
	swShowMaximized = 3
	swShow          = 5
	swRestore       = 9

	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	monitorDefaultToNearest = 2
	monitorInfoFlagPrimary  = 1
	mdtEffectiveDPI         = 0

	trayCallback = 0x8029
	trayCmdOpen  = 1
	trayCmdExit  = 2

	nimAdd    = 0
	nimDelete = 2

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100

	mbYesNo         = 0x00000004
	mbIconWarning   = 0x00000030
	mbDefButton2    = 0x00000100
	mbSetForeground = 0x00010000
	idYes           = 6
)

type winPoint struct {
	X, Y int32
}

type winRect struct {
	Left, Top, Right, Bottom int32
}

func (r winRect) toRect() Rect {
	return Rect{
		Left:   int(r.Left),
		Top:    int(r.Top),
		Right:  int(r.Right),
		Bottom: int(r.Bottom),
	}
}

type winMinMaxInfo struct {
	PtReserved     winPoint
	PtMaxSize      winPoint
	PtMaxPosition  winPoint
	PtMinTrackSize winPoint
	PtMaxTrackSize winPoint
}

type winMonitorInfo struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
}

func nativeSystemDPI() int {
	proc := user.NewProc("GetDpiForSystem")
	if proc.Find() == nil {
		dpi, _, _ := proc.Call()
		if dpi > 0 {
			return normalizeDPI(int(dpi))
		}
	}
	return baseDPI
}

func nativeMonitorDPI(hMon uintptr) int {
	if hMon != 0 {
		proc := shcore.NewProc("GetDpiForMonitor")
		if proc.Find() == nil {
			var dpiX, dpiY uint32
			hr, _, _ := proc.Call(hMon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)))
			if hr == 0 && dpiX > 0 {
				return normalizeDPI(int(dpiX))
			}
		}
	}
	return nativeSystemDPI()
}

func nativeMonitorInfo(hMon uintptr) (MonitorInfo, bool) {
	if hMon == 0 {
		return MonitorInfo{}, false
	}
	var mi winMonitorInfo
	mi.Size = uint32(unsafe.Sizeof(mi))
	ok, _, _ := user.NewProc("GetMonitorInfoW").Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ok == 0 {
		return MonitorInfo{}, false
	}
	work := mi.Work.toRect()
	if !work.Valid() {
		return MonitorInfo{}, false
	}
	return MonitorInfo{
		WorkArea: work,
		DPI:      nativeMonitorDPI(hMon),
		Primary:  mi.Flags&monitorInfoFlagPrimary != 0,
	}, true
}

var (
	enumMonitorsMu   sync.Mutex
	enumMonitorsOnce sync.Once
	enumMonitorsCB   uintptr
	enumMonitorsOut  *[]MonitorInfo
)

func nativeEnumMonitors() []MonitorInfo {
	enumMonitorsMu.Lock()
	defer enumMonitorsMu.Unlock()
	enumMonitorsOnce.Do(func() {
		enumMonitorsCB = windows.NewCallback(func(hMon, hdc, lprc, data uintptr) uintptr {
			if enumMonitorsOut != nil {
				if info, ok := nativeMonitorInfo(hMon); ok {
					*enumMonitorsOut = append(*enumMonitorsOut, info)
				}
			}
			return 1
		})
	})
	out := make([]MonitorInfo, 0, 2)
	enumMonitorsOut = &out
	defer func() { enumMonitorsOut = nil }()
	user.NewProc("EnumDisplayMonitors").Call(0, 0, enumMonitorsCB, 0)
	return out
}

func nativeMonitorForWindow(h uintptr) MonitorInfo {
	if h != 0 {
		hMon, _, _ := user.NewProc("MonitorFromWindow").Call(h, monitorDefaultToNearest)
		if info, ok := nativeMonitorInfo(hMon); ok {
			return info
		}
	}
	_, primary := sanitizeMonitors(nativeEnumMonitors())
	return primary
}

func nativeMonitorForRect(r Rect) MonitorInfo {
	if r.Valid() {
		rc := winRect{
			Left:   int32(r.Left),
			Top:    int32(r.Top),
			Right:  int32(r.Right),
			Bottom: int32(r.Bottom),
		}
		hMon, _, _ := user.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&rc)), monitorDefaultToNearest)
		if info, ok := nativeMonitorInfo(hMon); ok {
			return info
		}
	}
	_, primary := sanitizeMonitors(nativeEnumMonitors())
	return primary
}

func nativeGetWindowRect(h uintptr) (Rect, bool) {
	if h == 0 {
		return Rect{}, false
	}
	var rc winRect
	ok, _, _ := user.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&rc)))
	if ok == 0 {
		return Rect{}, false
	}
	r := rc.toRect()
	return r, r.Valid()
}

func nativeSetWindowPos(h uintptr, x, y, w, hgt int, flags uintptr) {
	if h == 0 || w <= 0 || hgt <= 0 {
		return
	}
	user.NewProc("SetWindowPos").Call(
		h,
		0,
		uintptr(int32(x)),
		uintptr(int32(y)),
		uintptr(int32(w)),
		uintptr(int32(hgt)),
		flags,
	)
}

func nativeWindowDPI(h uintptr) int {
	if h != 0 {
		proc := user.NewProc("GetDpiForWindow")
		if proc.Find() == nil {
			dpi, _, _ := proc.Call(h)
			if dpi > 0 {
				return normalizeDPI(int(dpi))
			}
		}
		hMon, _, _ := user.NewProc("MonitorFromWindow").Call(h, monitorDefaultToNearest)
		if hMon != 0 {
			return nativeMonitorDPI(hMon)
		}
	}
	return nativeSystemDPI()
}

type windowsHostOps struct {
	showWindow       func(h, cmd uintptr)
	isIconic         func(h uintptr) bool
	isZoomed         func(h uintptr) bool
	isWindowVisible  func(h uintptr) bool
	setForeground    func(h uintptr)
	postMessage      func(h, msg, wp, lp uintptr)
	callWindowProc   func(prev, h, msg, wp, lp uintptr) uintptr
	trackTrayMenu    func(h uintptr) uintptr
	confirmQuit      func(h uintptr, work activeWorkSummary) bool
	notifyTray       func(op uintptr) bool
	destroyWindow    func(h uintptr)
	getWindowRect    func(h uintptr) (Rect, bool)
	setWindowPos     func(h uintptr, x, y, w, hgt int, flags uintptr)
	getWindowDPI     func(h uintptr) int
	enumMonitors     func() []MonitorInfo
	monitorForWindow func(h uintptr) MonitorInfo
	monitorForRect   func(r Rect) MonitorInfo
}

func nativeMessageBox(owner uintptr, text, caption *uint16, flags uint32) uintptr {
	ret, _, _ := user.NewProc("MessageBoxW").Call(owner, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(caption)), uintptr(flags))
	return ret
}

func confirmQuitWithBox(owner uintptr, text string, msgBox func(owner uintptr, text, caption *uint16, flags uint32) uintptr) bool {
	textPtr, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return false
	}
	captionPtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	ret := msgBox(owner, textPtr, captionPtr, mbYesNo|mbIconWarning|mbDefButton2|mbSetForeground)
	runtime.KeepAlive(textPtr)
	runtime.KeepAlive(captionPtr)
	return ret == idYes
}

func trackNativeTrayMenu(h uintptr, postMessage func(h, msg, wp, lp uintptr)) uintptr {
	menu, _, _ := user.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return 0
	}
	user.NewProc("AppendMenuW").Call(menu, 0, trayCmdOpen, ptr("打开 Fleet"))
	user.NewProc("AppendMenuW").Call(menu, 0, trayCmdExit, ptr("退出"))
	var pos struct{ X, Y int32 }
	user.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pos)))
	user.NewProc("SetForegroundWindow").Call(h)
	cmd, _, _ := user.NewProc("TrackPopupMenu").Call(menu, tpmRightButton|tpmReturnCmd, uintptr(pos.X), uintptr(pos.Y), 0, h, 0)
	if postMessage != nil {
		postMessage(h, wmNull, 0, 0)
	}
	user.NewProc("DestroyMenu").Call(menu)
	return cmd
}

func defaultHostOps() windowsHostOps {
	postMsg := func(h, msg, wp, lp uintptr) {
		user.NewProc("PostMessageW").Call(h, msg, wp, lp)
	}
	isVisible := func(h uintptr) bool {
		v, _, _ := user.NewProc("IsWindowVisible").Call(h)
		return v != 0
	}
	return windowsHostOps{
		showWindow: func(h, cmd uintptr) {
			user.NewProc("ShowWindow").Call(h, cmd)
		},
		isIconic: func(h uintptr) bool {
			v, _, _ := user.NewProc("IsIconic").Call(h)
			return v != 0
		},
		isZoomed: func(h uintptr) bool {
			v, _, _ := user.NewProc("IsZoomed").Call(h)
			return v != 0
		},
		isWindowVisible: isVisible,
		setForeground: func(h uintptr) {
			user.NewProc("SetForegroundWindow").Call(h)
		},
		postMessage: postMsg,
		callWindowProc: func(prev, h, msg, wp, lp uintptr) uintptr {
			v, _, _ := user.NewProc("CallWindowProcW").Call(prev, h, msg, wp, lp)
			return v
		},
		trackTrayMenu: func(h uintptr) uintptr {
			return trackNativeTrayMenu(h, postMsg)
		},
		confirmQuit: func(h uintptr, work activeWorkSummary) bool {
			owner := h
			if owner != 0 && !isVisible(owner) {
				owner = 0
			}
			return confirmQuitWithBox(owner, work.confirmQuitPrompt(), nativeMessageBox)
		},
		getWindowRect:    nativeGetWindowRect,
		setWindowPos:     nativeSetWindowPos,
		getWindowDPI:     nativeWindowDPI,
		enumMonitors:     nativeEnumMonitors,
		monitorForWindow: nativeMonitorForWindow,
		monitorForRect:   nativeMonitorForRect,
	}
}

func revealCmd(iconic, zoomed bool) uintptr {
	if iconic {
		return swRestore
	}
	if zoomed {
		return swShowMaximized
	}
	return swShow
}

func revealWindow(h uintptr, ops windowsHostOps) {
	if h == 0 {
		return
	}
	cmd := revealCmd(ops.isIconic(h), ops.isZoomed(h))
	ops.showWindow(h, cmd)
	ops.setForeground(h)
}

func reveal(h uintptr) {
	revealWindow(h, defaultHostOps())
}

func activateExisting() bool {
	h, _, _ := user.NewProc("FindWindowW").Call(ptr("webview"), ptr(title))
	if h != 0 {
		reveal(h)
		return true
	}
	return false
}

type windowsHost struct {
	app          *App
	ops          windowsHostOps
	restart      uintptr
	previous     uintptr
	added        bool
	quitting     bool
	confirming   bool
	applying       bool
	pendingMonitor *MonitorInfo
	normalBounds   Rect
	normalDPI      int
	maximized      bool
	lastSaved      *WindowPlacement
}

func (h *windowsHost) destinationMonitorForRect(hwnd uintptr, r Rect) (MonitorInfo, bool) {
	if h.ops.monitorForRect != nil {
		if mon := h.ops.monitorForRect(r); mon.WorkArea.Valid() {
			return mon, true
		}
	}
	if h.ops.enumMonitors != nil {
		if monitors := h.ops.enumMonitors(); len(monitors) > 0 {
			validMonitors, primary := sanitizeMonitors(monitors)
			if mon, ok := pickIntersectingMonitor(r, validMonitors); ok {
				return mon, true
			}
			return primary, true
		}
	}
	if h.ops.monitorForWindow != nil {
		if mon := h.ops.monitorForWindow(hwnd); mon.WorkArea.Valid() {
			return mon, true
		}
	}
	return MonitorInfo{}, false
}

func (h *windowsHost) currentDPI(hwnd uintptr) int {
	if h.ops.getWindowDPI != nil {
		return normalizeDPI(h.ops.getWindowDPI(hwnd))
	}
	if h.normalDPI > 0 {
		return normalizeDPI(h.normalDPI)
	}
	return baseDPI
}

func (h *windowsHost) captureNormalFromWindow(hwnd uintptr) {
	if h.applying || hwnd == 0 || h.ops.getWindowRect == nil {
		return
	}
	if h.ops.isIconic(hwnd) || h.ops.isZoomed(hwnd) || !h.ops.isWindowVisible(hwnd) {
		return
	}
	r, ok := h.ops.getWindowRect(hwnd)
	if !ok || !r.Valid() || absInt(r.Left) > maxAbsSavedCoord || absInt(r.Top) > maxAbsSavedCoord {
		return
	}
	h.normalBounds = r
	h.normalDPI = h.currentDPI(hwnd)
	h.maximized = false
}

func (h *windowsHost) snapshotBeforeHideOrClose(hwnd uintptr) {
	if h.applying || hwnd == 0 {
		return
	}
	if h.ops.isZoomed(hwnd) {
		h.maximized = true
	} else if !h.ops.isIconic(hwnd) && h.ops.isWindowVisible(hwnd) {
		h.captureNormalFromWindow(hwnd)
	}
	h.persistPlacement(hwnd)
}

func (h *windowsHost) persistPlacement(hwnd uintptr) {
	if h.app == nil || h.applying {
		return
	}
	if !h.normalBounds.Valid() {
		h.captureNormalFromWindow(hwnd)
		if !h.normalBounds.Valid() {
			return
		}
	}
	p := placementFromRect(h.normalBounds, h.normalDPI, h.maximized)
	if h.lastSaved != nil && *h.lastSaved == p {
		return
	}
	if h.app.saveWindowPlacement(p) == nil {
		saved := p
		h.lastSaved = &saved
	}
}

func (h *windowsHost) applyInitialPlacement(hwnd uintptr, resolved ResolvedPlacement, background bool) {
	if hwnd == 0 {
		return
	}
	h.normalBounds = resolved.Bounds
	h.normalDPI = normalizeDPI(resolved.DPI)
	h.maximized = resolved.Maximized

	h.applying = true
	if h.ops.setWindowPos != nil && resolved.Bounds.Valid() {
		h.ops.setWindowPos(hwnd, resolved.Bounds.Left, resolved.Bounds.Top, resolved.Bounds.Width(), resolved.Bounds.Height(), swpNoZOrder|swpNoActivate)
	}
	if background && h.added {
		h.ops.showWindow(hwnd, swHide)
	} else if resolved.Maximized {
		h.ops.showWindow(hwnd, swShowMaximized)
	} else {
		h.ops.showWindow(hwnd, swShow)
	}
	h.applying = false
}

func (h *windowsHost) reveal(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	if h.ops.isIconic(hwnd) {
		h.ops.showWindow(hwnd, swRestore)
		if !h.ops.isZoomed(hwnd) {
			h.ensureVisibleAfterReveal(hwnd, false)
		}
		h.ops.setForeground(hwnd)
		return
	}
	wantMax := h.ops.isZoomed(hwnd) || (!h.ops.isWindowVisible(hwnd) && h.maximized)
	if h.ensureVisibleAfterReveal(hwnd, wantMax) {
		h.ops.setForeground(hwnd)
		return
	}
	h.ops.showWindow(hwnd, revealCmd(false, wantMax))
	h.ops.setForeground(hwnd)
}

func (h *windowsHost) ensureVisibleAfterReveal(hwnd uintptr, wantMax bool) bool {
	if h.ops.enumMonitors == nil || h.ops.setWindowPos == nil {
		return false
	}
	monitors := h.ops.enumMonitors()
	if len(monitors) == 0 {
		return false
	}
	refRect := h.normalBounds
	refDPI := h.normalDPI
	if !refRect.Valid() && h.ops.getWindowRect != nil {
		if r, ok := h.ops.getWindowRect(hwnd); ok {
			refRect = r
			refDPI = h.currentDPI(hwnd)
		}
	}
	if !refRect.Valid() {
		return false
	}
	resolved, needsMove := ensureVisibleOnMonitors(refRect, refDPI, wantMax, monitors)
	if !needsMove {
		return false
	}
	h.applying = true
	if wantMax && h.ops.isZoomed(hwnd) {
		h.ops.showWindow(hwnd, swRestore)
	}
	h.ops.setWindowPos(hwnd, resolved.Bounds.Left, resolved.Bounds.Top, resolved.Bounds.Width(), resolved.Bounds.Height(), swpNoZOrder|swpNoActivate)
	h.normalBounds = resolved.Bounds
	h.normalDPI = resolved.DPI
	h.maximized = wantMax
	if wantMax {
		h.ops.showWindow(hwnd, swShowMaximized)
	} else {
		h.ops.showWindow(hwnd, swShow)
	}
	h.applying = false
	h.persistPlacement(hwnd)
	return true
}

func (h *windowsHost) shouldQuit(hwnd uintptr) bool {
	if h.confirming {
		return false
	}
	if h.app == nil {
		return true
	}
	work := h.app.activeWork()
	if !work.Active() {
		return true
	}
	h.confirming = true
	confirmed := false
	if h.ops.confirmQuit != nil {
		confirmed = h.ops.confirmQuit(hwnd, work)
	}
	h.confirming = false
	return confirmed
}

// lparamPtr converts a Win32 WndProc LPARAM (pointing to OS-managed memory)
// into an unsafe.Pointer without triggering go vet's unsafeptr warning.
func lparamPtr(lp uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&lp))
}

func (h *windowsHost) wndProc(hwnd, msg, wp, lp uintptr) uintptr {
	if h.restart != 0 && msg == h.restart {
		if h.ops.notifyTray != nil {
			h.added = h.ops.notifyTray(nimAdd)
		}
		return 0
	}
	switch msg {
	case wmGetMinMaxInfo:
		ret := h.ops.callWindowProc(h.previous, hwnd, msg, wp, lp)
		if lp != 0 {
			var mon MonitorInfo
			hasMon := false
			if h.pendingMonitor != nil && h.pendingMonitor.WorkArea.Valid() {
				mon = *h.pendingMonitor
				hasMon = true
			} else if h.ops.monitorForWindow != nil {
				mon = h.ops.monitorForWindow(hwnd)
				hasMon = mon.WorkArea.Valid()
			}
			if hasMon {
				minW, minH := minTrackSize(mon.WorkArea, mon.DPI)
				mmi := (*winMinMaxInfo)(lparamPtr(lp))
				mmi.PtMinTrackSize = winPoint{X: int32(minW), Y: int32(minH)}
			}
		}
		return ret
	case wmDpiChanged:
		newDPI := normalizeDPI(int(wp & 0xFFFF))
		if lp != 0 && !h.ops.isZoomed(hwnd) && !h.ops.isIconic(hwnd) {
			suggested := (*winRect)(lparamPtr(lp)).toRect()
			if suggested.Valid() && h.ops.setWindowPos != nil {
				destMon, hasDest := h.destinationMonitorForRect(hwnd, suggested)
				applied := suggested
				if hasDest {
					applied = fitSuggestedDPIRect(suggested, destMon.WorkArea)
				}
				h.applying = true
				if hasDest {
					mon := destMon
					mon.DPI = newDPI
					h.pendingMonitor = &mon
				}
				h.ops.setWindowPos(hwnd, applied.Left, applied.Top, applied.Width(), applied.Height(), swpNoZOrder|swpNoActivate)
				h.pendingMonitor = nil
				if h.ops.getWindowRect != nil {
					if actual, ok := h.ops.getWindowRect(hwnd); ok && actual.Valid() &&
						absInt(actual.Left) <= maxAbsSavedCoord && absInt(actual.Top) <= maxAbsSavedCoord {
						applied = actual
					}
				}
				h.normalBounds = applied
				h.normalDPI = newDPI
				h.maximized = false
				h.applying = false
				h.persistPlacement(hwnd)
			}
		}
		return 0
	case wmMove:
		ret := h.ops.callWindowProc(h.previous, hwnd, msg, wp, lp)
		h.captureNormalFromWindow(hwnd)
		return ret
	case wmSize:
		ret := h.ops.callWindowProc(h.previous, hwnd, msg, wp, lp)
		if !h.applying {
			switch wp {
			case sizeMaximized:
				h.maximized = true
				h.persistPlacement(hwnd)
			case sizeRestored:
				if h.ops.isWindowVisible(hwnd) {
					wasMax := h.maximized
					h.captureNormalFromWindow(hwnd)
					if wasMax {
						h.persistPlacement(hwnd)
					}
				}
			case sizeMinimized:
				// Preserve normalBounds and maximized state while minimized.
			}
		}
		return ret
	case wmExitSizeMove:
		ret := h.ops.callWindowProc(h.previous, hwnd, msg, wp, lp)
		h.captureNormalFromWindow(hwnd)
		h.persistPlacement(hwnd)
		return ret
	case trayCallback:
		switch lp {
		case wmLButtonUp, wmLButtonDblClk:
			h.reveal(hwnd)
		case wmRButtonUp:
			if h.confirming || h.ops.trackTrayMenu == nil {
				return 0
			}
			cmd := h.ops.trackTrayMenu(hwnd)
			if cmd == trayCmdOpen {
				h.reveal(hwnd)
			} else if cmd == trayCmdExit {
				if h.shouldQuit(hwnd) {
					h.snapshotBeforeHideOrClose(hwnd)
					h.quitting = true
					if h.ops.destroyWindow != nil {
						h.ops.destroyWindow(hwnd)
					}
				}
			}
		}
		return 0
	case wmClose:
		if !h.quitting {
			if h.added && h.app != nil && h.app.settings().Tray {
				h.snapshotBeforeHideOrClose(hwnd)
				h.ops.showWindow(hwnd, swHide)
				return 0
			}
			if !h.shouldQuit(hwnd) {
				return 0
			}
			h.snapshotBeforeHideOrClose(hwnd)
			h.quitting = true
		}
	case wmEndSession:
		if wp != 0 {
			h.snapshotBeforeHideOrClose(hwnd)
			h.quitting = true
		}
	case wmDestroy:
		h.persistPlacement(hwnd)
		if h.ops.notifyTray != nil {
			h.ops.notifyTray(nimDelete)
		}
	}
	return h.ops.callWindowProc(h.previous, hwnd, msg, wp, lp)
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
	saved, _ := a.loadWindowPlacement()
	initial := resolveWindowPlacement(saved, nativeEnumMonitors())
	w := view.NewWithOptions(view.WebViewOptions{DataPath: filepath.Join(a.dir, "WebView"), AutoFocus: true,
		WindowOptions: view.WindowOptions{Title: title, Center: false, Width: uint(initial.Bounds.Width()), Height: uint(initial.Bounds.Height()), IconId: 1}})
	if w == nil {
		alert("WebView2 初始化失败。")
		return
	}
	hwnd := uintptr(w.Window())
	icon, _, _ := user.NewProc("SendMessageW").Call(hwnd, 0x7F, 1, 0)
	if icon == 0 {
		icon, _, _ = user.NewProc("GetClassLongPtrW").Call(hwnd, ^uintptr(13))
	}
	if icon == 0 {
		icon, _, _ = user.NewProc("LoadIconW").Call(0, 32512)
	}
	item := notification{Hwnd: hwnd, ID: 1, Flags: 7, Message: trayCallback, Icon: icon}
	item.Size = uint32(unsafe.Sizeof(item))
	tip, _ := windows.UTF16FromString(title)
	copy(item.Tip[:], tip)
	notify := func(op uintptr) bool {
		ret, _, _ := trayNotify.Call(op, uintptr(unsafe.Pointer(&item)))
		return ret != 0
	}
	restart, _, _ := user.NewProc("RegisterWindowMessageW").Call(ptr("TaskbarCreated"))
	ops := defaultHostOps()
	ops.notifyTray = notify
	ops.destroyWindow = func(uintptr) { w.Destroy() }
	host := &windowsHost{app: a, ops: ops, restart: restart}
	proc := windows.NewCallback(host.wndProc)
	host.previous, _, _ = user.NewProc("SetWindowLongPtrW").Call(hwnd, ^uintptr(3), proc)
	if host.previous != 0 {
		host.added = notify(nimAdd)
	}
	background := len(os.Args) > 1 && os.Args[1] == "--background"
	host.applyInitialPlacement(hwnd, initial, background)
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
	createJob        func() (windows.Handle, error)
	configureJob     func(job windows.Handle) error
	openProcess      func(pid uint32) (windows.Handle, error)
	assignToJob      func(job, proc windows.Handle) error
	resumeProcess    func(pid uint32) error
	terminateJob     func(job windows.Handle, code uint32) error
	terminateOne     func(proc windows.Handle, code uint32) error
	closeHandle      func(h windows.Handle) error
	errorWaitTimeout time.Duration
}

const (
	winStillActive          uint32 = 259
	defaultWinErrorWaitTime        = 500 * time.Millisecond
)

func resumeWindowsProcess(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)

	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	if err := windows.Thread32First(snap, &te); err != nil {
		return err
	}
	resumed := 0
	for {
		if te.OwnerProcessID == pid {
			th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
			if err != nil {
				return err
			}
			_, resumeErr := windows.ResumeThread(th)
			_ = windows.CloseHandle(th)
			if resumeErr != nil {
				return resumeErr
			}
			resumed++
		}
		if err := windows.Thread32Next(snap, &te); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return err
		}
	}
	if resumed == 0 {
		return errors.New("未找到待恢复的主线程")
	}
	return nil
}

func waitBounded(waitCh <-chan error, timeout time.Duration) (error, bool) {
	if timeout <= 0 {
		timeout = defaultWinErrorWaitTime
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-waitCh:
		return err, true
	case <-timer.C:
		return nil, false
	}
}

func waitCmdBounded(cmd *exec.Cmd, timeout time.Duration) {
	ch := make(chan error, 1)
	go func() {
		ch <- cmd.Wait()
	}()
	_, _ = waitBounded(ch, timeout)
}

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
	assignToJob:      windows.AssignProcessToJobObject,
	resumeProcess:    resumeWindowsProcess,
	terminateJob:     windows.TerminateJobObject,
	terminateOne:     windows.TerminateProcess,
	closeHandle:      windows.CloseHandle,
	errorWaitTimeout: defaultWinErrorWaitTime,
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
	jobClosed := false
	closeJob := func() {
		if !jobClosed {
			jobClosed = true
			_ = ops.closeHandle(job)
		}
	}
	defer closeJob()

	if err := ops.configureJob(job); err != nil {
		closeJob()
		return &processScopeError{reason: "无法配置本机任务隔离作业对象", cause: err}
	}

	// Start the child suspended so Job Object ownership is established before
	// any child code (or wrapper-spawned worker) can execute.
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &windows.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED

	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		closeJob()
		waitCmdBounded(cmd, ops.errorWaitTimeout)
		return &processScopeError{reason: "无法确认本机任务进程归属：未获取到有效进程编号"}
	}

	// Go's os.Process keeps the process handle open until cmd.Wait() returns,
	// so cmd.Process.Pid cannot be reused by Windows before cmd.Wait().
	pid := uint32(cmd.Process.Pid)
	procHandle, err := ops.openProcess(pid)
	if err != nil {
		_ = cmd.Process.Kill()
		closeJob()
		waitCmdBounded(cmd, ops.errorWaitTimeout)
		return &processScopeError{reason: "无法打开本机任务进程句柄以绑定作业对象", cause: err}
	}

	if assignErr := ops.assignToJob(job, procHandle); assignErr != nil {
		// Fail closed without resuming the child so no CLI code runs outside the job.
		_ = ops.terminateOne(procHandle, 1)
		_ = ops.closeHandle(procHandle)
		closeJob()
		waitCmdBounded(cmd, ops.errorWaitTimeout)
		return &processScopeError{reason: "无法将本机任务绑定到隔离作业对象", cause: assignErr}
	}
	_ = ops.closeHandle(procHandle)

	if err := ctx.Err(); err != nil {
		termErr := ops.terminateJob(job, 1)
		closeJob()
		waitCmdBounded(cmd, ops.errorWaitTimeout)
		if termErr != nil {
			return &processScopeError{reason: "终止本机任务作业对象失败", cause: termErr}
		}
		return err
	}

	if resumeErr := ops.resumeProcess(pid); resumeErr != nil {
		_ = ops.terminateJob(job, 1)
		closeJob()
		waitCmdBounded(cmd, ops.errorWaitTimeout)
		return &processScopeError{reason: "无法恢复本机任务进程执行", cause: resumeErr}
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err := <-waitCh:
		return err
	case <-ctx.Done():
		termErr := ops.terminateJob(job, 1)
		closeJob()
		if termErr != nil {
			_, _ = waitBounded(waitCh, ops.errorWaitTimeout)
			return &processScopeError{reason: "终止本机任务作业对象失败", cause: termErr}
		}
		<-waitCh
		return ctx.Err()
	}
}
