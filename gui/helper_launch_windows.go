//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// launchWindowsElevatedProcess starts the current executable elevated with
// the given args (no --wait-for-parent; used for the helper process, which
// connects back over its authenticated named pipe).
func launchWindowsElevatedProcess(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve exe path: %w", err)
	}
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	params, _ := syscall.UTF16PtrFromString(quoteElevateArgs(args))
	dir, _ := syscall.UTF16PtrFromString("")
	proc := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")
	ret, _, _ := proc.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(dir)),
		uintptr(0), // SW_HIDE
	)
	if ret <= 32 {
		return fmt.Errorf("elevation request failed (code %d): approve the UAC prompt to let the privileged helper manage TUN/WinDivert and the kill switch", ret)
	}
	return nil
}
