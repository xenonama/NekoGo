//go:build windows

package main

import (
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

const (
	gclpHIcon   int32 = -14
	gclpHIconSm int32 = -34
)

var (
	windowIconMu    sync.Mutex
	windowBigIcon   w32.HICON
	windowSmallIcon w32.HICON

	windowIconUser32          = syscall.NewLazyDLL("user32.dll")
	procSetClassLongPtrWindow = windowIconUser32.NewProc("SetClassLongPtrW")
	procSetClassLongWindow    = windowIconUser32.NewProc("SetClassLongW")
)

// installWindowIcons gives the main Wails window explicit big and small icons.
//
// Wails beta.20 only sends WM_SETICON ICON_BIG, and its resource lookup asks
// for icon group ID 3 while rsrc embeds the only group as ID 1. The fallback
// uses the PNG option for ICON_BIG, but ICON_SMALL stays unset, so the Windows
// taskbar falls back to the generic IDI_APPLICATION icon (or a stale cached
// one). Setting both window icons from the clean multi-size ICO fixes the
// taskbar, Alt+Tab and title bar together.
func installWindowIcons(window *application.WebviewWindow) {
	if window == nil {
		return
	}
	apply := func() { applyWindowIcons(window) }
	window.RegisterHook(events.Common.WindowRuntimeReady, func(*application.WindowEvent) { apply() })
	window.RegisterHook(events.Common.WindowShow, func(*application.WindowEvent) { apply() })
}

func applyWindowIcons(window *application.WebviewWindow) {
	if window == nil {
		return
	}
	native := window.NativeWindow()
	if native == nil {
		return
	}
	hwnd := w32.HWND(uintptr(native))
	if hwnd == 0 {
		return
	}
	big, small := appWindowIcons()
	// Set ICON_SMALL before ICON_BIG. Sending ICON_SMALL2 after ICON_SMALL
	// makes Windows alias ICON_BIG to the small handle on some builds; plain
	// ICON_SMALL already services SMALL2 queries.
	if small != 0 {
		w32.SendMessage(hwnd, w32.WM_SETICON, w32.ICON_SMALL, uintptr(small))
		setWindowClassLong(hwnd, gclpHIconSm, uintptr(small))
	}
	if big != 0 {
		w32.SendMessage(hwnd, w32.WM_SETICON, w32.ICON_BIG, uintptr(big))
		w32.SetApplicationIcon(uintptr(hwnd), big)
		setWindowClassLong(hwnd, gclpHIcon, uintptr(big))
	}
}

// appWindowIcons lazily creates the window HICONs once and keeps them alive
// for the process lifetime, as required for handles installed with WM_SETICON.
func appWindowIcons() (big, small w32.HICON) {
	windowIconMu.Lock()
	defer windowIconMu.Unlock()
	if windowBigIcon != 0 || windowSmallIcon != 0 {
		return windowBigIcon, windowSmallIcon
	}
	source := appIconICO
	if len(source) == 0 {
		source = appIconPNG
	}
	if len(source) == 0 {
		return 0, 0
	}
	if h, err := w32.CreateLargeHIconFromImage(source); err == nil {
		windowBigIcon = h
	}
	if h, err := w32.CreateSmallHIconFromImage(source); err == nil {
		windowSmallIcon = h
	}
	return windowBigIcon, windowSmallIcon
}

func setWindowClassLong(hwnd w32.HWND, index int32, value uintptr) {
	proc := procSetClassLongPtrWindow
	if unsafe.Sizeof(uintptr(0)) == 4 {
		proc = procSetClassLongWindow
	}
	_, _, _ = proc.Call(uintptr(hwnd), uintptr(index), value)
}
