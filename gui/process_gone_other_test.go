//go:build !windows

package main

import (
	"os"
	"syscall"
)

// processGone reports whether pid no longer names a live process.
func processGone(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	return p.Signal(syscall.Signal(0)) != nil
}
