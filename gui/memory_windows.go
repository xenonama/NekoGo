//go:build windows

package main

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

var (
	memPsapi                 = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemoryInfo = memPsapi.NewProc("GetProcessMemoryInfo")
	memKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procSetProcessWorkingSet = memKernel32.NewProc("SetProcessWorkingSetSize")
)

func processMemoryUsage() (workingSet, private uint64) {
	var c processMemoryCountersEx
	c.CB = uint32(unsafe.Sizeof(c))
	r, _, _ := procGetProcessMemoryInfo.Call(
		uintptr(windows.CurrentProcess()),
		uintptr(unsafe.Pointer(&c)),
		uintptr(c.CB),
	)
	if r == 0 {
		return 0, 0
	}
	return uint64(c.WorkingSetSize), uint64(c.PrivateUsage)
}

func trimProcessWorkingSet() {
	// (-1, -1) tells the memory manager to trim the working set now.
	_, _, _ = procSetProcessWorkingSet.Call(
		uintptr(windows.CurrentProcess()),
		^uintptr(0),
		^uintptr(0),
	)
}
