package main

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wsOverlappedWindow = 0x00CF0000
	swShowNormal       = 1
	swMinimize         = 6
	idNo               = 7
	idCancel           = 2
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

var (
	testWndClassOnce sync.Once
	testWndClassName *uint16
	testWndClassErr  error
)

func ensureTestWindowClass() (*uint16, error) {
	testWndClassOnce.Do(func() {
		className, err := windows.UTF16PtrFromString("FleetHostTestWindowClass")
		if err != nil {
			testWndClassErr = err
			return
		}
		hInst, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
		defProc := user.NewProc("DefWindowProcW").Addr()
		wc := wndClassExW{
			Size:      uint32(unsafe.Sizeof(wndClassExW{})),
			WndProc:   defProc,
			Instance:  hInst,
			ClassName: className,
		}
		atom, _, callErr := user.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			testWndClassErr = fmt.Errorf("RegisterClassExW failed: %w", callErr)
			return
		}
		testWndClassName = className
	})
	return testWndClassName, testWndClassErr
}

func isWindowAlive(h uintptr) bool {
	v, _, _ := user.NewProc("IsWindow").Call(h)
	return v != 0
}

func isWindowVisibleWin(h uintptr) bool {
	v, _, _ := user.NewProc("IsWindowVisible").Call(h)
	return v != 0
}

func isWindowZoomedWin(h uintptr) bool {
	v, _, _ := user.NewProc("IsZoomed").Call(h)
	return v != 0
}

func isWindowIconicWin(h uintptr) bool {
	v, _, _ := user.NewProc("IsIconic").Call(h)
	return v != 0
}

// newTestWin32Host creates a real Win32 top-level window on the current locked
// OS thread and subclasses it with windowsHost.wndProc via SetWindowLongPtrW,
// exercising the exact same native message dispatch wiring as showApp.
func newTestWin32Host(t *testing.T, a *App, configureOps func(*windowsHostOps)) (uintptr, *windowsHost) {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)

	className, err := ensureTestWindowClass()
	if err != nil {
		t.Fatal(err)
	}
	hInst, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
	titlePtr, err := windows.UTF16PtrFromString("Fleet Host Test")
	if err != nil {
		t.Fatal(err)
	}
	hwnd, _, callErr := user.NewProc("CreateWindowExW").Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlappedWindow,
		100, 100, 640, 480,
		0, 0, hInst, 0,
	)
	runtime.KeepAlive(titlePtr)
	if hwnd == 0 {
		t.Fatalf("CreateWindowExW failed: %v", callErr)
	}
	t.Cleanup(func() {
		if isWindowAlive(hwnd) {
			user.NewProc("DestroyWindow").Call(hwnd)
		}
	})

	ops := defaultHostOps()
	ops.destroyWindow = func(h uintptr) {
		user.NewProc("DestroyWindow").Call(h)
	}
	ops.notifyTray = func(op uintptr) bool {
		return true
	}
	ops.confirmQuit = func(uintptr, activeWorkSummary) bool {
		t.Errorf("unexpected confirmQuit call")
		return false
	}
	if configureOps != nil {
		configureOps(&ops)
	}

	restart, _, _ := user.NewProc("RegisterWindowMessageW").Call(ptr("TaskbarCreated"))
	host := &windowsHost{
		app:     a,
		ops:     ops,
		restart: restart,
		added:   true,
	}
	proc := windows.NewCallback(host.wndProc)
	prev, _, _ := user.NewProc("SetWindowLongPtrW").Call(hwnd, ^uintptr(3), proc)
	if prev == 0 {
		t.Fatal("SetWindowLongPtrW failed to subclass test window")
	}
	host.previous = prev

	user.NewProc("ShowWindow").Call(hwnd, swShowNormal)
	return hwnd, host
}

func setTraySetting(t *testing.T, a *App, tray bool) {
	t.Helper()
	s := a.settings()
	s.Tray = tray
	if err := a.configureGeneral(s); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmQuitMessageBoxDefaultsToStayOpen(t *testing.T) {
	var gotOwner uintptr
	var gotFlags uint32
	var gotText, gotCaption string

	run := func(ret uintptr) bool {
		return confirmQuitWithBox(0x1234, "当前仍有1 个运行中任务", func(owner uintptr, text, caption *uint16, flags uint32) uintptr {
			gotOwner = owner
			gotFlags = flags
			gotText = windows.UTF16PtrToString(text)
			gotCaption = windows.UTF16PtrToString(caption)
			return ret
		})
	}

	if run(idNo) {
		t.Fatal("IDNO must stay open")
	}
	if run(idCancel) {
		t.Fatal("IDCANCEL must stay open")
	}
	if run(0) {
		t.Fatal("MessageBox error (0) must default to staying open")
	}
	if !run(idYes) {
		t.Fatal("IDYES must confirm quit")
	}

	wantFlags := uint32(mbYesNo | mbIconWarning | mbDefButton2 | mbSetForeground)
	if gotFlags != wantFlags {
		t.Fatalf("unexpected MessageBox flags: got 0x%x, want 0x%x", gotFlags, wantFlags)
	}
	if gotOwner != 0x1234 {
		t.Fatalf("unexpected owner: got 0x%x", gotOwner)
	}
	if !strings.Contains(gotText, "运行中任务") || gotCaption != title {
		t.Fatalf("unexpected prompt/caption: %q / %q", gotText, gotCaption)
	}
}

func TestWindowsHostCloseWithTrayOnHidesAndKeepsWorkRunning(t *testing.T) {
	a := testApp(t)
	setTraySetting(t, a, true)

	cancelled := false
	a.guard.Lock()
	a.workers["job-1"] = func() { cancelled = true }
	a.guard.Unlock()

	confirmCalls := 0
	hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
		ops.confirmQuit = func(uintptr, activeWorkSummary) bool {
			confirmCalls++
			return true
		}
	})

	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)

	if confirmCalls != 0 {
		t.Fatalf("closing with tray residency on must not prompt, got %d prompts", confirmCalls)
	}
	if !isWindowAlive(hwnd) {
		t.Fatal("window must remain alive when hidden to tray")
	}
	if isWindowVisibleWin(hwnd) {
		t.Fatal("window must be hidden after WM_CLOSE with tray residency on")
	}
	if host.quitting {
		t.Fatal("host.quitting must remain false when hiding to tray")
	}
	if cancelled || !a.activeWork().Active() {
		t.Fatal("active work must continue undisturbed when hiding to tray")
	}
}

func TestWindowsHostCloseWithTrayOffProtectsActiveWorkAndExitsWhenIdle(t *testing.T) {
	t.Run("active_job_stay_then_quit", func(t *testing.T) {
		a := testApp(t)
		setTraySetting(t, a, false)

		cancelled := false
		a.guard.Lock()
		a.workers["job-1"] = func() { cancelled = true }
		a.guard.Unlock()

		confirmChoice := false
		confirmCalls := 0
		var lastWork activeWorkSummary
		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.confirmQuit = func(_ uintptr, work activeWorkSummary) bool {
				confirmCalls++
				lastWork = work
				return confirmChoice
			}
		})

		// First close: user chooses Stay.
		user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
		if confirmCalls != 1 || lastWork.Jobs != 1 {
			t.Fatalf("expected 1 confirmation for 1 active job, got calls=%d work=%+v", confirmCalls, lastWork)
		}
		if !isWindowAlive(hwnd) || !isWindowVisibleWin(hwnd) {
			t.Fatal("window must stay open and visible when user chooses stay")
		}
		if host.quitting || cancelled || !a.activeWork().Active() {
			t.Fatal("choosing stay must leave active work untouched")
		}

		// Second close: user chooses Quit.
		confirmChoice = true
		user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
		if confirmCalls != 2 {
			t.Fatalf("expected 2 confirmations, got %d", confirmCalls)
		}
		if !host.quitting || isWindowAlive(hwnd) {
			t.Fatal("window must be destroyed after user confirms quit")
		}
	})

	t.Run("tray_registration_failed_still_protects_active_chat", func(t *testing.T) {
		a := testApp(t)
		setTraySetting(t, a, true)

		a.guard.Lock()
		a.chat = func() {}
		a.guard.Unlock()

		confirmCalls := 0
		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.confirmQuit = func(_ uintptr, work activeWorkSummary) bool {
				confirmCalls++
				if !work.Chat {
					t.Errorf("expected active chat in confirmation, got %+v", work)
				}
				return false
			}
		})
		host.added = false // Simulate Shell_NotifyIconW failure.

		user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
		if confirmCalls != 1 {
			t.Fatalf("expected confirmation when tray registration failed, got %d", confirmCalls)
		}
		if !isWindowAlive(hwnd) || !isWindowVisibleWin(hwnd) {
			t.Fatal("window must remain open when user chooses stay")
		}
	})

	t.Run("idle_and_queued_schedule_exit_directly_without_prompt", func(t *testing.T) {
		a := testApp(t)
		setTraySetting(t, a, false)

		// Add an idle configured schedule (queued loop waiting for next round).
		a.guard.Lock()
		a.loops["sched-1"] = func() {}
		a.guard.Unlock()
		if err := a.save("loops", "sched-1", Loop{ID: "sched-1", State: "queued", Next: now() + 600000}); err != nil {
			t.Fatal(err)
		}

		confirmCalls := 0
		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.confirmQuit = func(uintptr, activeWorkSummary) bool {
				confirmCalls++
				return false
			}
		})

		user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
		if confirmCalls != 0 {
			t.Fatalf("idle / queued schedule must exit directly without prompt, got %d prompts", confirmCalls)
		}
		if !host.quitting || isWindowAlive(hwnd) {
			t.Fatal("window must close directly when no work is active")
		}
	})
}

func TestWindowsHostTrayExitProtectsActiveWorkAndExitsWhenIdle(t *testing.T) {
	t.Run("active_loop_stay_then_quit", func(t *testing.T) {
		a := testApp(t)
		setTraySetting(t, a, true)

		a.guard.Lock()
		a.loops["loop-1"] = func() {}
		a.guard.Unlock()
		if err := a.save("loops", "loop-1", Loop{ID: "loop-1", State: "running"}); err != nil {
			t.Fatal(err)
		}

		confirmChoice := false
		confirmCalls := 0
		var lastWork activeWorkSummary
		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.trackTrayMenu = func(uintptr) uintptr { return trayCmdExit }
			ops.confirmQuit = func(_ uintptr, work activeWorkSummary) bool {
				confirmCalls++
				lastWork = work
				return confirmChoice
			}
		})

		// Hide to tray first, then click Tray Exit -> Stay.
		user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
		if isWindowVisibleWin(hwnd) {
			t.Fatal("expected window to be hidden in tray")
		}

		user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmRButtonUp)
		if confirmCalls != 1 || lastWork.Loops != 1 {
			t.Fatalf("expected 1 confirmation for active loop, got calls=%d work=%+v", confirmCalls, lastWork)
		}
		if host.quitting || !isWindowAlive(hwnd) {
			t.Fatal("choosing stay on tray exit must keep Fleet alive")
		}

		// Click Tray Exit -> Quit.
		confirmChoice = true
		user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmRButtonUp)
		if confirmCalls != 2 {
			t.Fatalf("expected 2 confirmations, got %d", confirmCalls)
		}
		if !host.quitting || isWindowAlive(hwnd) {
			t.Fatal("confirming tray exit must destroy window")
		}
	})

	t.Run("idle_exits_directly_without_prompt", func(t *testing.T) {
		a := testApp(t)
		setTraySetting(t, a, true)

		confirmCalls := 0
		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.trackTrayMenu = func(uintptr) uintptr { return trayCmdExit }
			ops.confirmQuit = func(uintptr, activeWorkSummary) bool {
				confirmCalls++
				return false
			}
		})

		user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmRButtonUp)
		if confirmCalls != 0 {
			t.Fatalf("idle tray exit must not prompt, got %d prompts", confirmCalls)
		}
		if !host.quitting || isWindowAlive(hwnd) {
			t.Fatal("idle tray exit must destroy window directly")
		}
	})
}

func TestWindowsHostRevealPreservesMaximizedAndRestoresMinimized(t *testing.T) {
	a := testApp(t)
	setTraySetting(t, a, true)

	hwnd, _ := newTestWin32Host(t, a, func(ops *windowsHostOps) {
		ops.trackTrayMenu = func(uintptr) uintptr { return trayCmdOpen }
	})

	// 1. Maximized -> hidden to tray (WM_CLOSE) -> restored via tray click: stays maximized.
	user.NewProc("ShowWindow").Call(hwnd, swShowMaximized)
	if !isWindowZoomedWin(hwnd) {
		t.Fatal("precondition: window should be maximized")
	}
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if isWindowVisibleWin(hwnd) {
		t.Fatal("window should be hidden after WM_CLOSE with tray on")
	}
	user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmLButtonUp)
	if !isWindowVisibleWin(hwnd) || !isWindowZoomedWin(hwnd) || isWindowIconicWin(hwnd) {
		t.Fatalf("restoring hidden maximized window lost maximized state: visible=%v zoomed=%v iconic=%v",
			isWindowVisibleWin(hwnd), isWindowZoomedWin(hwnd), isWindowIconicWin(hwnd))
	}

	// 2. Maximized -> already visible -> reveal via tray menu Open: stays maximized.
	user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmRButtonUp)
	if !isWindowVisibleWin(hwnd) || !isWindowZoomedWin(hwnd) {
		t.Fatalf("revealing visible maximized window lost maximized state: visible=%v zoomed=%v",
			isWindowVisibleWin(hwnd), isWindowZoomedWin(hwnd))
	}

	// 3. Maximized -> minimized -> reveal: restores maximized.
	user.NewProc("ShowWindow").Call(hwnd, swMinimize)
	if !isWindowIconicWin(hwnd) {
		t.Fatal("precondition: window should be minimized")
	}
	reveal(hwnd)
	if !isWindowVisibleWin(hwnd) || !isWindowZoomedWin(hwnd) || isWindowIconicWin(hwnd) {
		t.Fatalf("restoring minimized maximized window lost maximized state: visible=%v zoomed=%v iconic=%v",
			isWindowVisibleWin(hwnd), isWindowZoomedWin(hwnd), isWindowIconicWin(hwnd))
	}

	// 4. Normal -> minimized -> reveal: restores normal (not maximized, not iconic).
	user.NewProc("ShowWindow").Call(hwnd, swRestore)
	if isWindowZoomedWin(hwnd) {
		t.Fatal("precondition: window should be normal")
	}
	user.NewProc("ShowWindow").Call(hwnd, swMinimize)
	if !isWindowIconicWin(hwnd) {
		t.Fatal("precondition: normal window should be minimized")
	}
	reveal(hwnd)
	if !isWindowVisibleWin(hwnd) || isWindowZoomedWin(hwnd) || isWindowIconicWin(hwnd) {
		t.Fatalf("restoring minimized normal window had wrong state: visible=%v zoomed=%v iconic=%v",
			isWindowVisibleWin(hwnd), isWindowZoomedWin(hwnd), isWindowIconicWin(hwnd))
	}

	// 5. Normal -> hidden -> reveal: restores normal and visible.
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if isWindowVisibleWin(hwnd) {
		t.Fatal("normal window should be hidden")
	}
	reveal(hwnd)
	if !isWindowVisibleWin(hwnd) || isWindowZoomedWin(hwnd) || isWindowIconicWin(hwnd) {
		t.Fatalf("restoring hidden normal window had wrong state: visible=%v zoomed=%v iconic=%v",
			isWindowVisibleWin(hwnd), isWindowZoomedWin(hwnd), isWindowIconicWin(hwnd))
	}
}

func TestWindowsHostDoesNotBlockSystemShutdown(t *testing.T) {
	a := testApp(t)
	setTraySetting(t, a, false)

	a.guard.Lock()
	a.workers["job-1"] = func() {}
	a.guard.Unlock()

	confirmCalls := 0
	hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
		ops.confirmQuit = func(uintptr, activeWorkSummary) bool {
			confirmCalls++
			return false
		}
	})

	allow, _, _ := user.NewProc("SendMessageW").Call(hwnd, wmQueryEndSession, 0, 0)
	if allow == 0 {
		t.Fatal("WM_QUERYENDSESSION must return TRUE to avoid blocking Windows shutdown")
	}
	if confirmCalls != 0 {
		t.Fatalf("WM_QUERYENDSESSION must not prompt, got %d prompts", confirmCalls)
	}

	user.NewProc("SendMessageW").Call(hwnd, wmEndSession, 1, 0)
	if !host.quitting {
		t.Fatal("WM_ENDSESSION(TRUE) should mark host as quitting")
	}
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if confirmCalls != 0 {
		t.Fatalf("WM_CLOSE during Windows shutdown must not prompt, got %d prompts", confirmCalls)
	}
}

func TestWindowsHostGuardsTaskbarCreatedZeroAndReentrancy(t *testing.T) {
	a := testApp(t)
	setTraySetting(t, a, false)
	a.guard.Lock()
	a.workers["job-1"] = func() {}
	a.guard.Unlock()

	notifyCalls := 0
	confirmCalls := 0
	hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
		ops.notifyTray = func(op uintptr) bool {
			if op == nimAdd {
				notifyCalls++
			}
			return true
		}
		ops.confirmQuit = func(h uintptr, _ activeWorkSummary) bool {
			confirmCalls++
			// Simulate a re-entrant WM_CLOSE while the confirmation dialog is open.
			user.NewProc("SendMessageW").Call(h, wmClose, 0, 0)
			return false
		}
	})

	// If RegisterWindowMessageW failed (0), WM_NULL must not trigger tray re-add.
	host.restart = 0
	user.NewProc("SendMessageW").Call(hwnd, wmNull, 0, 0)
	if notifyCalls != 0 {
		t.Fatalf("WM_NULL must not trigger TaskbarCreated when restart==0, got %d calls", notifyCalls)
	}

	// Trigger close with re-entrant close inside confirmQuit; only 1 dialog should run.
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if confirmCalls != 1 {
		t.Fatalf("re-entrant close while confirming must be ignored, got %d confirm calls", confirmCalls)
	}
	if !isWindowAlive(hwnd) {
		t.Fatal("window must remain alive after staying open")
	}
}

func runnerPrimaryMonitor(t *testing.T) MonitorInfo {
	t.Helper()
	_, primary := sanitizeMonitors(nativeEnumMonitors())
	if !primary.WorkArea.Valid() {
		t.Fatalf("expected valid runner primary work area, got %+v", primary)
	}
	return primary
}

func TestWindowsHostRestoresSavedPlacementAndPreservesNormalAcrossMaxAndTray(t *testing.T) {
	// Real Win32 window on the Windows runner's actual primary work area.
	primary := runnerPrimaryMonitor(t)
	work := primary.WorkArea

	w1 := min(900, max(work.Width()-80, 320))
	h1 := min(600, max(work.Height()-80, 240))
	left1 := work.Left + 24
	top1 := work.Top + 20

	a := testApp(t)
	setTraySetting(t, a, true)

	// 1. Start window with saved normal bounds.
	initialSaved := WindowPlacement{
		Left:      left1,
		Top:       top1,
		Width:     w1,
		Height:    h1,
		DPI:       primary.DPI,
		Maximized: false,
	}
	if err := a.saveWindowPlacement(initialSaved); err != nil {
		t.Fatal(err)
	}

	hwnd, host := newTestWin32Host(t, a, nil)
	resolved := resolveWindowPlacement(&initialSaved, []MonitorInfo{primary})
	host.applyInitialPlacement(hwnd, resolved, false)

	gotRect, ok := nativeGetWindowRect(hwnd)
	if !ok {
		t.Fatal("GetWindowRect failed after applyInitialPlacement")
	}
	if gotRect != resolved.Bounds {
		t.Fatalf("startup bounds mismatch: got %+v, want %+v", gotRect, resolved.Bounds)
	}

	// 2. Move and resize the real Win32 window, then end size/move.
	w2 := min(w1-20, work.Width()-40)
	h2 := min(h1-20, work.Height()-40)
	if w2 < 320 {
		w2 = w1
	}
	if h2 < 240 {
		h2 = h1
	}
	left2 := min(left1+16, work.Right-w2)
	top2 := min(top1+14, work.Bottom-h2)
	nativeSetWindowPos(hwnd, left2, top2, w2, h2, swpNoZOrder|swpNoActivate)
	user.NewProc("SendMessageW").Call(hwnd, wmExitSizeMove, 0, 0)

	movedRect, ok := nativeGetWindowRect(hwnd)
	if !ok {
		t.Fatal("GetWindowRect failed after move/resize")
	}
	savedAfterMove, ok := a.loadWindowPlacement()
	if !ok {
		t.Fatal("expected placement to be persisted after WM_EXITSIZEMOVE")
	}
	if savedAfterMove.Rect() != movedRect || savedAfterMove.Maximized {
		t.Fatalf("persisted normal bounds mismatch after resize: got %+v, want rect %+v maximized=false", savedAfterMove, movedRect)
	}

	// 3. Maximize -> hide to tray -> reopen via tray -> verify normal bounds were NOT overwritten.
	user.NewProc("ShowWindow").Call(hwnd, swShowMaximized)
	if !isWindowZoomedWin(hwnd) {
		t.Fatal("precondition: window should be maximized")
	}
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if isWindowVisibleWin(hwnd) {
		t.Fatal("window should be hidden to tray")
	}

	savedWhileHidden, ok := a.loadWindowPlacement()
	if !ok {
		t.Fatal("expected placement persisted when hiding maximized window to tray")
	}
	if !savedWhileHidden.Maximized {
		t.Fatalf("expected Maximized=true when hidden while maximized, got %+v", savedWhileHidden)
	}
	if savedWhileHidden.Rect() != movedRect {
		t.Fatalf("maximizing/hiding corrupted saved normal bounds: got %+v, want %+v", savedWhileHidden.Rect(), movedRect)
	}

	// Reopen from tray: stays maximized and normal bounds remain intact.
	user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmLButtonUp)
	if !isWindowVisibleWin(hwnd) || !isWindowZoomedWin(hwnd) {
		t.Fatalf("reopening maximized window from tray failed: visible=%v zoomed=%v", isWindowVisibleWin(hwnd), isWindowZoomedWin(hwnd))
	}

	// Restore to normal, then destroy/exit: persisted placement is normal with movedRect.
	user.NewProc("ShowWindow").Call(hwnd, swRestore)
	if isWindowZoomedWin(hwnd) {
		t.Fatal("window should be restored to normal")
	}
	setTraySetting(t, a, false)
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if isWindowAlive(hwnd) {
		t.Fatal("window should be destroyed on exit")
	}

	savedOnExit, ok := a.loadWindowPlacement()
	if !ok {
		t.Fatal("expected placement persisted on exit")
	}
	if savedOnExit.Maximized || savedOnExit.Rect() != movedRect {
		t.Fatalf("unexpected placement after restore+exit: got %+v, want normal rect %+v", savedOnExit, movedRect)
	}

	// 4. Simulate second startup with saved Maximized=true: window maximizes and keeps normal bounds.
	savedOnExit.Maximized = true
	if err := a.saveWindowPlacement(*savedOnExit); err != nil {
		t.Fatal(err)
	}
	hwnd2, host2 := newTestWin32Host(t, a, nil)
	loaded2, ok := a.loadWindowPlacement()
	if !ok {
		t.Fatal("failed to reload saved placement")
	}
	resolved2 := resolveWindowPlacement(loaded2, []MonitorInfo{primary})
	host2.applyInitialPlacement(hwnd2, resolved2, false)
	if !isWindowVisibleWin(hwnd2) || !isWindowZoomedWin(hwnd2) {
		t.Fatalf("second startup did not restore maximized state: visible=%v zoomed=%v", isWindowVisibleWin(hwnd2), isWindowZoomedWin(hwnd2))
	}
	if host2.normalBounds != movedRect {
		t.Fatalf("second startup lost normal bounds: got %+v, want %+v", host2.normalBounds, movedRect)
	}
}

func TestWindowsHostDPIChangedAndMinMaxInfo(t *testing.T) {
	a := testApp(t)
	primary := runnerPrimaryMonitor(t)
	work := primary.WorkArea

	// Simulated small high-DPI monitor for WM_GETMINMAXINFO and WM_DPICHANGED verification.
	smallW := min(720, max(work.Width()-40, 320))
	smallH := min(500, max(work.Height()-40, 240))
	smallMon := MonitorInfo{WorkArea: Rect{0, 0, smallW, smallH}, DPI: 144, Primary: true}
	hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
		ops.monitorForWindow = func(uintptr) MonitorInfo { return smallMon }
		ops.monitorForRect = func(Rect) MonitorInfo { return smallMon }
	})

	// 1. WM_GETMINMAXINFO clamps minimum track size to the small monitor's work area.
	var mmi winMinMaxInfo
	user.NewProc("SendMessageW").Call(hwnd, wmGetMinMaxInfo, 0, uintptr(unsafe.Pointer(&mmi)))
	if int(mmi.PtMinTrackSize.X) != smallW || int(mmi.PtMinTrackSize.Y) != smallH {
		t.Fatalf("WM_GETMINMAXINFO did not clamp min track size to small work area: got %+v, want %dx%d", mmi.PtMinTrackSize, smallW, smallH)
	}

	// 2. WM_DPICHANGED preserves an already-valid suggested rect when normal and persists new DPI.
	suggested := winRect{
		Left:   int32(smallMon.WorkArea.Left),
		Top:    int32(smallMon.WorkArea.Top),
		Right:  int32(smallMon.WorkArea.Right),
		Bottom: int32(smallMon.WorkArea.Bottom),
	}
	newDPI := uintptr(144 | (144 << 16))
	ret, _, _ := user.NewProc("SendMessageW").Call(hwnd, wmDpiChanged, newDPI, uintptr(unsafe.Pointer(&suggested)))
	if ret != 0 {
		t.Fatalf("WM_DPICHANGED must return 0, got %d", ret)
	}
	gotRect, ok := nativeGetWindowRect(hwnd)
	if !ok {
		t.Fatal("GetWindowRect failed after WM_DPICHANGED")
	}
	if gotRect != suggested.toRect() {
		t.Fatalf("WM_DPICHANGED did not apply valid suggested rect: got %+v, want %+v", gotRect, suggested.toRect())
	}
	if host.normalDPI != 144 {
		t.Fatalf("expected normalDPI=144 after WM_DPICHANGED, got %d", host.normalDPI)
	}
	saved, ok := a.loadWindowPlacement()
	if !ok || saved.Rect() != suggested.toRect() || saved.DPI != 144 || saved.Maximized {
		t.Fatalf("unexpected persisted placement after WM_DPICHANGED: got %+v ok=%v, want rect=%+v dpi=144", saved, ok, suggested.toRect())
	}

	// 3. WM_DPICHANGED while maximized must not overwrite saved normalBounds.
	user.NewProc("ShowWindow").Call(hwnd, swShowMaximized)
	if !isWindowZoomedWin(hwnd) {
		t.Fatal("precondition: window should be maximized")
	}
	bogusMaxSuggested := winRect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}
	user.NewProc("SendMessageW").Call(hwnd, wmDpiChanged, uintptr(192|(192<<16)), uintptr(unsafe.Pointer(&bogusMaxSuggested)))
	if host.normalBounds != suggested.toRect() || host.normalDPI != 144 {
		t.Fatalf("WM_DPICHANGED while maximized corrupted normal bounds: bounds=%+v dpi=%d", host.normalBounds, host.normalDPI)
	}
}

func TestWindowsHostDPIChangedFitsToSimulatedWorkAreas(t *testing.T) {
	// Native Win32 HWND tests with simulated smaller and negative-coordinate
	// destination work areas (simulated monitor geometry on the single-monitor runner).
	primary := runnerPrimaryMonitor(t)
	work := primary.WorkArea

	t.Run("oversized_offscreen_suggestion_clamped_to_smaller_work_area_and_persisted", func(t *testing.T) {
		a := testApp(t)
		smallW := min(720, max(work.Width()-80, 400))
		smallH := min(500, max(work.Height()-80, 320))
		smallDest := MonitorInfo{
			WorkArea: Rect{Left: 0, Top: 0, Right: smallW, Bottom: smallH},
			DPI:      144,
			Primary:  true,
		}

		var queriedRect Rect
		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.monitorForRect = func(r Rect) MonitorInfo {
				queriedRect = r
				return smallDest
			}
		})

		oversized := winRect{
			Left:   120,
			Top:    -80,
			Right:  int32(120 + smallW + 500),
			Bottom: int32(-80 + smallH + 400),
		}
		ret, _, _ := user.NewProc("SendMessageW").Call(hwnd, wmDpiChanged, uintptr(144|(144<<16)), uintptr(unsafe.Pointer(&oversized)))
		if ret != 0 {
			t.Fatalf("WM_DPICHANGED must return 0, got %d", ret)
		}
		if queriedRect != oversized.toRect() {
			t.Fatalf("destination monitor was not resolved for proposed rect: got %+v, want %+v", queriedRect, oversized.toRect())
		}

		gotRect, ok := nativeGetWindowRect(hwnd)
		if !ok {
			t.Fatal("GetWindowRect failed after WM_DPICHANGED")
		}
		if gotRect != smallDest.WorkArea {
			t.Fatalf("oversized WM_DPICHANGED rect was not fitted to smaller work area: got %+v, want %+v", gotRect, smallDest.WorkArea)
		}
		if host.normalBounds != smallDest.WorkArea || host.normalDPI != 144 {
			t.Fatalf("host normal state mismatch: bounds=%+v dpi=%d, want bounds=%+v dpi=144", host.normalBounds, host.normalDPI, smallDest.WorkArea)
		}
		saved, ok := a.loadWindowPlacement()
		if !ok || saved.Rect() != smallDest.WorkArea || saved.DPI != 144 || saved.Maximized {
			t.Fatalf("persisted placement mismatch after oversized WM_DPICHANGED: got %+v ok=%v, want %+v dpi=144", saved, ok, smallDest.WorkArea)
		}
	})

	t.Run("negative_coordinate_work_area_preserves_valid_and_fits_offscreen_or_oversized", func(t *testing.T) {
		a := testApp(t)
		negW := min(960, max(work.Width()-40, 640))
		negH := min(640, max(work.Height()-40, 480))
		negWork := Rect{Left: -negW, Top: 0, Right: 0, Bottom: negH}
		negDest := MonitorInfo{WorkArea: negWork, DPI: 96, Primary: false}

		hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
			ops.monitorForRect = func(Rect) MonitorInfo { return negDest }
		})

		minW, minH := minTrackSize(negWork, 96)
		validW := min(max(minW, negW-80), negW)
		validH := min(max(minH, negH-60), negH)
		validLeft := negWork.Left + (negW-validW)/2
		validTop := negWork.Top + (negH-validH)/2

		// 1. Already-valid suggestion on negative-coordinate monitor is preserved without double scaling.
		validSuggested := winRect{
			Left:   int32(validLeft),
			Top:    int32(validTop),
			Right:  int32(validLeft + validW),
			Bottom: int32(validTop + validH),
		}
		ret, _, _ := user.NewProc("SendMessageW").Call(hwnd, wmDpiChanged, uintptr(96|(96<<16)), uintptr(unsafe.Pointer(&validSuggested)))
		if ret != 0 {
			t.Fatalf("WM_DPICHANGED must return 0, got %d", ret)
		}
		gotRect, ok := nativeGetWindowRect(hwnd)
		if !ok {
			t.Fatal("GetWindowRect failed after valid negative-coord WM_DPICHANGED")
		}
		if gotRect != validSuggested.toRect() {
			t.Fatalf("already-valid negative-coord suggestion altered: got %+v, want %+v", gotRect, validSuggested.toRect())
		}
		saved, ok := a.loadWindowPlacement()
		if !ok || saved.Rect() != validSuggested.toRect() || saved.DPI != 96 {
			t.Fatalf("persisted placement mismatch for valid negative-coord suggestion: got %+v ok=%v, want %+v", saved, ok, validSuggested.toRect())
		}

		// 2. Offscreen suggestion (left edge offscreen, title bar above top) is pulled inside without rescaling.
		offscreenSuggested := winRect{
			Left:   int32(negWork.Left - 140),
			Top:    -90,
			Right:  int32(negWork.Left - 140 + validW),
			Bottom: int32(-90 + validH),
		}
		wantClamped := Rect{
			Left:   negWork.Left,
			Top:    negWork.Top,
			Right:  negWork.Left + validW,
			Bottom: negWork.Top + validH,
		}
		user.NewProc("SendMessageW").Call(hwnd, wmDpiChanged, uintptr(96|(96<<16)), uintptr(unsafe.Pointer(&offscreenSuggested)))
		gotRect, ok = nativeGetWindowRect(hwnd)
		if !ok {
			t.Fatal("GetWindowRect failed after offscreen negative-coord WM_DPICHANGED")
		}
		if gotRect != wantClamped {
			t.Fatalf("offscreen negative-coord suggestion not fitted cleanly: got %+v, want %+v", gotRect, wantClamped)
		}
		saved, ok = a.loadWindowPlacement()
		if !ok || saved.Rect() != wantClamped || saved.DPI != 96 {
			t.Fatalf("persisted placement mismatch for offscreen negative-coord suggestion: got %+v ok=%v, want %+v", saved, ok, wantClamped)
		}

		// 3. Oversized + offscreen suggestion at 144 DPI is clamped to the negative-coordinate work area.
		negDest.DPI = 144
		oversizedNeg := winRect{
			Left:   int32(negWork.Left - 200),
			Top:    -100,
			Right:  120,
			Bottom: int32(negWork.Bottom + 200),
		}
		user.NewProc("SendMessageW").Call(hwnd, wmDpiChanged, uintptr(144|(144<<16)), uintptr(unsafe.Pointer(&oversizedNeg)))
		gotRect, ok = nativeGetWindowRect(hwnd)
		if !ok {
			t.Fatal("GetWindowRect failed after oversized negative-coord WM_DPICHANGED")
		}
		if gotRect != negWork {
			t.Fatalf("oversized negative-coord suggestion not clamped to work area: got %+v, want %+v", gotRect, negWork)
		}
		if host.normalBounds != negWork || host.normalDPI != 144 {
			t.Fatalf("host normal state mismatch: bounds=%+v dpi=%d, want %+v dpi=144", host.normalBounds, host.normalDPI, negWork)
		}
		saved, ok = a.loadWindowPlacement()
		if !ok || saved.Rect() != negWork || saved.DPI != 144 || saved.Maximized {
			t.Fatalf("persisted placement mismatch for oversized negative-coord suggestion: got %+v ok=%v, want %+v dpi=144", saved, ok, negWork)
		}
	})
}

func TestWindowsHostTrayReopenAfterSimulatedMonitorRemoval(t *testing.T) {
	// Uses a real Win32 window on the runner with simulated monitor topology
	// changes (cannot claim real physical dual-monitor verification).
	a := testApp(t)
	setTraySetting(t, a, true)

	primary := runnerPrimaryMonitor(t)
	surviving := MonitorInfo{WorkArea: primary.WorkArea, DPI: primary.DPI, Primary: true}
	monitors := []MonitorInfo{
		{WorkArea: Rect{-1920, 0, 0, 1040}, DPI: 144, Primary: false},
		surviving,
	}

	hwnd, host := newTestWin32Host(t, a, func(ops *windowsHostOps) {
		ops.enumMonitors = func() []MonitorInfo { return monitors }
		ops.monitorForWindow = func(uintptr) MonitorInfo { return surviving }
	})

	// Hide to tray while recording normal bounds that belonged to the secondary monitor.
	host.normalBounds = Rect{-1600, 120, -400, 880}
	host.normalDPI = 144
	host.maximized = false
	user.NewProc("SendMessageW").Call(hwnd, wmClose, 0, 0)
	if isWindowVisibleWin(hwnd) {
		t.Fatal("window should be hidden in tray")
	}

	// Simulate unplugging the secondary negative-coordinate monitor before reopening.
	monitors = []MonitorInfo{surviving}
	user.NewProc("SendMessageW").Call(hwnd, trayCallback, 0, wmLButtonUp)

	if !isWindowVisibleWin(hwnd) {
		t.Fatal("window should be visible after tray reopen")
	}
	gotRect, ok := nativeGetWindowRect(hwnd)
	if !ok {
		t.Fatal("GetWindowRect failed after tray reopen")
	}
	if gotRect.Left < surviving.WorkArea.Left || gotRect.Top < surviving.WorkArea.Top ||
		gotRect.Right > surviving.WorkArea.Right || gotRect.Bottom > surviving.WorkArea.Bottom {
		t.Fatalf("reopened window %+v is outside surviving work area %+v", gotRect, surviving.WorkArea)
	}
}

