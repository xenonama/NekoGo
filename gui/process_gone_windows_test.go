//go:build windows

package main

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// processGone reports whether pid no longer names a live process.
func processGone(pid int) bool {
	h, err := syscall.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return true
	}
	_ = syscall.CloseHandle(h)
	return false
}
