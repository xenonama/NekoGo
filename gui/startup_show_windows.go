//go:build windows

package main

import (
	"sync"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"golang.org/x/sys/windows"
)

// startupInfoHidesWindow reports whether the process was started with
// STARTF_USESHOWWINDOW/SW_HIDE. Win32 applies that show state to the
// process's FIRST ShowWindow call, so Wails' ShowWindow(SW_SHOW) is
// overridden and the window stays invisible.
func startupInfoHidesWindow(si *windows.StartupInfo) bool {
	return si.Flags&windows.STARTF_USESHOWWINDOW != 0 && si.ShowWindow == windows.SW_HIDE
}

// launchedHidden reports whether this process inherited a hidden-window
// startup state. The only GUI process launched that way is a self-update
// target started by a helper from a build before the relaunch fix; engine
// children and the helper itself never create a window.
func launchedHidden() bool {
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	_ = windows.GetStartupInfo(&si)
	return startupInfoHidesWindow(&si)
}

// selfHealHiddenLaunch re-shows the window once the runtime is ready when
// an older self-update helper launched this build with SW_HIDE. Win32
// consumes that startup show state on the FIRST ShowWindow call, so a
// single Show can still be overridden to hidden; the second call is the
// one that actually makes the window visible. This lets beta.5 users
// recover even though their helper still carries the old hidden relaunch.
func selfHealHiddenLaunch(window *application.WebviewWindow) {
	if !launchedHidden() {
		return
	}
	var once sync.Once
	window.RegisterHook(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		once.Do(func() {
			application.InvokeAsync(func() {
				window.Show()
				window.Show()
				window.Focus()
			})
		})
	})
}
