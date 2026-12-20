//go:build !windows

package main

import "runtime"

func processMemoryUsage() (workingSet, private uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.Sys, ms.HeapAlloc
}

func trimProcessWorkingSet() { runtime.GC() }
