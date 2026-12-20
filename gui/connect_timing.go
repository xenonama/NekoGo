package main

// Feature 48: staged connect timings. Connect preparation (profile lookup,
// scan-best application, validation, core resolution) overlaps the
// background orphan-core scan, and each stage duration is recorded so the
// UI can show where a slow connect spent its time.

import (
	"sync"
	"time"
)

type ConnectStage struct {
	Name       string `json:"name"`
	StartMs    int64  `json:"startMs"`
	DurationMs int64  `json:"durationMs"`
	Overlapped bool   `json:"overlapped,omitempty"`
}

type ConnectTrace struct {
	ProfileID  string         `json:"profileId"`
	StartedAt  string         `json:"startedAt"`
	FinishedAt string         `json:"finishedAt,omitempty"`
	TotalMs    int64          `json:"totalMs"`
	Overlapped int64          `json:"overlappedMs,omitempty"`
	Success    bool           `json:"success"`
	Error      string         `json:"error,omitempty"`
	Stages     []ConnectStage `json:"stages"`
}

type connectTraceBuilder struct {
	t0         time.Time
	started    string
	profile    string
	mu         sync.Mutex
	stages     []ConnectStage
	overlapped int64
}

func (a *App) beginConnectTrace(profileID string) *connectTraceBuilder {
	b := &connectTraceBuilder{t0: time.Now(), profile: profileID, started: time.Now().UTC().Format(time.RFC3339)}
	b.stages = []ConnectStage{}
	return b
}

func (b *connectTraceBuilder) add(name string, start time.Time, overlapped bool) {
	if b == nil || start.IsZero() {
		return
	}
	ms := time.Since(start).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	stage := ConnectStage{
		Name:       name,
		StartMs:    start.Sub(b.t0).Milliseconds(),
		DurationMs: ms,
		Overlapped: overlapped,
	}
	b.mu.Lock()
	b.stages = append(b.stages, stage)
	if overlapped {
		b.overlapped += ms
	}
	b.mu.Unlock()
}

func (b *connectTraceBuilder) finish(a *App, err error) {
	if b == nil || a == nil {
		return
	}
	tr := ConnectTrace{
		ProfileID:  b.profile,
		StartedAt:  b.started,
		FinishedAt: time.Now().UTC().Format(time.RFC3339),
		TotalMs:    time.Since(b.t0).Milliseconds(),
		Success:    err == nil,
	}
	if err != nil {
		tr.Error = err.Error()
	}
	b.mu.Lock()
	tr.Stages = append([]ConnectStage(nil), b.stages...)
	ov := b.overlapped
	b.mu.Unlock()
	if ov > tr.TotalMs {
		ov = tr.TotalMs
	}
	tr.Overlapped = ov
	a.connectTraceMu.Lock()
	a.lastConnectTrace = &tr
	a.connectTraceMu.Unlock()
	a.emitEvent("nekogo:connect-stages", tr)
}

// ConnectStages returns the stages of the most recent Connect attempt (nil
// before the first attempt).
func (a *App) ConnectStages() *ConnectTrace {
	if a == nil {
		return nil
	}
	a.connectTraceMu.Lock()
	defer a.connectTraceMu.Unlock()
	if a.lastConnectTrace == nil {
		return nil
	}
	cp := *a.lastConnectTrace
	cp.Stages = append([]ConnectStage(nil), a.lastConnectTrace.Stages...)
	return &cp
}
