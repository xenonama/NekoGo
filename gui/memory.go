package main

// Feature 46: trim memory while minimized / in the tray. After the
// configured delay the app drops stale log-buffer entries, asks the runtime
// for a GC + OS working-set trim, and reports the before/after working set
// through MemoryStats() for the About page. The frontend receives
// "nekogo:window-state" and "nekogo:memory-trimmed" events so it can suspend
// pollers and drop its chart buffers while hidden.

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"time"
)

type MemoryStats struct {
	WorkingSetBytes   uint64 `json:"workingSetBytes"`
	PrivateBytes      uint64 `json:"privateBytes"`
	BeforeBytes       uint64 `json:"beforeBytes,omitempty"`
	AfterBytes        uint64 `json:"afterBytes,omitempty"`
	TrimmedAt         string `json:"trimmedAt,omitempty"`
	TrimCount         int    `json:"trimCount"`
	Minimized         bool   `json:"minimized"`
	TrimScheduled     bool   `json:"trimScheduled"`
	LogBufferEntries  int    `json:"logBufferEntries"`
	MemoryTrimMinutes int    `json:"memoryTrimMinutes"`
	HeapAllocBytes    uint64 `json:"heapAllocBytes"`
}

// memoryTrimDelay is a test seam (default: minutes from settings).
var memoryTrimDelay = func(minutes int) time.Duration {
	return time.Duration(minutes) * time.Minute
}

// memoryTrimHook is a test seam invoked after buffers are released.
var memoryTrimHook = func() {}

const trimmedLogBufferCap = 500

func (a *App) emitEvent(name string, data any) {
	if a == nil || a.wailsApp == nil || a.wailsApp.Event == nil {
		return
	}
	a.wailsApp.Event.Emit(name, data)
}

// MemoryStats reports current working set and the last trim's before/after.
func (a *App) MemoryStats() MemoryStats {
	ws, priv := processMemoryUsage()
	a.memMu.Lock()
	st := a.memStats
	trimmed := a.memTrimmed
	scheduled := a.memTimer != nil
	a.memMu.Unlock()
	st.WorkingSetBytes = ws
	st.PrivateBytes = priv
	st.TrimmedAt = trimmed
	st.TrimScheduled = scheduled
	st.LogBufferEntries = len(a.LogHistory())
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st.HeapAllocBytes = ms.Alloc
	if a.store != nil {
		st.MemoryTrimMinutes = a.store.GetSettings().MemoryTrimMinutes
	}
	return st
}

// NoteWindowMinimized is called by the Wails window event hooks (minimise,
// hide-to-tray, restore, show). While hidden it schedules the delayed trim;
// restoring cancels a pending trim and tells the frontend to resume pollers.
func (a *App) NoteWindowMinimized(min bool) {
	if a == nil {
		return
	}
	a.memMu.Lock()
	was := a.memMinimized
	a.memMinimized = min
	a.memStats.Minimized = min
	if a.memTimer != nil {
		a.memTimer.Stop()
		a.memTimer = nil
	}
	minutes := 0
	if a.store != nil {
		minutes = a.store.GetSettings().MemoryTrimMinutes
	}
	if min && minutes > 0 {
		var timer *time.Timer
		timer = time.AfterFunc(memoryTrimDelay(minutes), func() {
			a.memMu.Lock()
			if a.memTimer == timer {
				a.memTimer = nil
			}
			a.memMu.Unlock()
			a.trimMemoryNow(true)
		})
		a.memTimer = timer
	}
	a.memMu.Unlock()
	if was != min {
		a.emitEvent("nekogo:window-state", map[string]any{"minimized": min, "suspended": min})
	}
}

// trimMemoryNow releases backend buffers, runs a GC + working-set trim and
// records before/after. Called by the delayed minimized timer or the manual
// About-page Trim button.
func (a *App) trimMemoryNow(scheduled bool) MemoryStats {
	if a == nil {
		return MemoryStats{}
	}
	if scheduled {
		a.memMu.Lock()
		hidden := a.memMinimized
		a.memMu.Unlock()
		if !hidden {
			// Restored before the timer fired: do not trim a visible app.
			return a.MemoryStats()
		}
	}
	before, _ := processMemoryUsage()
	// Release older log entries while hidden; the UI still has its own DOM
	// copy and the cap keeps recent diagnostics available.
	a.logMu.Lock()
	if len(a.logBuf) > trimmedLogBufferCap {
		keep := make([]LogEntry, trimmedLogBufferCap)
		copy(keep, a.logBuf[len(a.logBuf)-trimmedLogBufferCap:])
		a.logBuf = keep
	}
	a.logMu.Unlock()
	memoryTrimHook()
	runtime.GC()
	debug.FreeOSMemory()
	trimProcessWorkingSet()
	after, _ := processMemoryUsage()
	now := time.Now().UTC().Format(time.RFC3339)
	a.memMu.Lock()
	a.memStats.TrimCount++
	a.memStats.BeforeBytes = before
	a.memStats.AfterBytes = after
	a.memTrimmed = now
	a.memMu.Unlock()
	a.emitEvent("nekogo:memory-trimmed", map[string]any{
		"beforeBytes": before, "afterBytes": after, "trimmedAt": now,
	})
	return a.MemoryStats()
}

// TrimMemoryNow is the manual About-page action.
func (a *App) TrimMemoryNow() MemoryStats {
	return a.trimMemoryNow(false)
}

// LogHistory returns a copy of the current in-memory log buffer.
func (a *App) LogHistory() []LogEntry {
	a.logMu.RLock()
	defer a.logMu.RUnlock()
	out := make([]LogEntry, len(a.logBuf))
	copy(out, a.logBuf)
	return out
}

func memoryTrimNote(st MemoryStats) string {
	if st.TrimmedAt == "" {
		return fmt.Sprintf("working set %d MB; no trim yet", st.WorkingSetBytes/(1<<20))
	}
	return fmt.Sprintf("working set %d MB (trimmed from %d MB at %s, %d trim(s))",
		st.WorkingSetBytes/(1<<20), st.BeforeBytes/(1<<20), st.TrimmedAt, st.TrimCount)
}
