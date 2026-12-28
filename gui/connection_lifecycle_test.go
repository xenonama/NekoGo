package main

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// TestStopGatedEphemeralProbesCancelsOnlyGated: a live Start preempts
// probes that may hold a temporary spoof/Aether engine, but must leave
// ordinary throwaway-core latency pings alone (they share no WinDivert
// front or WARP identity with the connection).
func TestStopGatedEphemeralProbesCancelsOnlyGated(t *testing.T) {
	m := NewCoreManager(nil, nil)
	gctx, gcancel, ggen := m.ephProbeCtxWith(probeOwnerProxies, true)
	defer gcancel()
	defer m.ephProbeForget(ggen)
	octx, ocancel, ogen := m.ephProbeCtxWith(probeOwnerProxies, false)
	defer ocancel()
	defer m.ephProbeForget(ogen)

	var gStops, oStops atomic.Int32
	m.ephProbeAddStop(ggen, func() { gStops.Add(1) })
	m.ephProbeAddStop(ogen, func() { oStops.Add(1) })

	if !m.stopGatedEphemeralProbes() {
		t.Fatal("stopGatedEphemeralProbes = false, want true with a gated probe in flight")
	}
	select {
	case <-gctx.Done():
	case <-time.After(time.Second):
		t.Fatal("gated probe context not cancelled")
	}
	if err := octx.Err(); err != nil {
		t.Fatalf("ordinary probe cancelled too: %v", err)
	}
	if got := gStops.Load(); got != 1 {
		t.Fatalf("gated stop hooks ran %d times, want 1", got)
	}
	if got := oStops.Load(); got != 0 {
		t.Fatalf("ordinary stop hooks ran %d times, want 0", got)
	}
	// A second pass must not re-run hooks for already-stopped probes.
	if m.stopGatedEphemeralProbes() {
		t.Fatal("second stopGatedEphemeralProbes = true, want false")
	}
	if got := gStops.Load(); got != 1 {
		t.Fatalf("gated stop hooks ran again: %d, want 1", got)
	}
}

// TestAetherStartContextCancelledAbortsWarmup: cancelling the probe
// context makes a throwaway Aether engine start return promptly with
// context.Canceled and reap the child it spawned, so a live Start can
// take the gate without waiting out the readiness budget.
func TestAetherStartContextCancelledAbortsWarmup(t *testing.T) {
	bin, pidFile := lingerHelperBinary(t)
	withAetherLingerExe(t, bin)
	m := NewAetherManager(make(chan LogEntry, 512))
	p := &Profile{ID: "a-cancel", Protocol: "aether", Aether: aetherSettings{Protocol: "wg"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		_, err := m.startContext(ctx, p, DefaultSettings())
		errCh <- err
	}()
	pid := waitHelperPID(t, pidFile, 10*time.Second)
	t0 := time.Now()
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("startContext err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("startContext did not abort after context cancellation")
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("cancelled Aether start took %v, want prompt abort", d)
	}
	if m.Running() {
		t.Fatal("Aether manager still reports running after cancelled start")
	}
	waitProcessGone(t, pid, 5*time.Second)
}

// TestSpoofStartContextCancelledAbortsWarmup: cancelling the context
// while a throwaway spoof engine is still waiting for its readiness line
// stops the engine and returns context.Canceled instead of sitting out
// the startup timeout.
func TestSpoofStartContextCancelledAbortsWarmup(t *testing.T) {
	buildSpoofRelayMock(t)
	t.Setenv("SPOOFRELAY_DELAY_MS", "5000")
	m := NewSpoofManager(make(chan LogEntry, 256))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- m.startContext(ctx, spoofTestProfile(), spoofTestSettings())
	}()
	waitFor(t, "spoof engine child spawned", m.IsRunning)
	cfgPath := m.GetConfigPath()
	if cfgPath == "" {
		t.Fatal("spoof engine spawned without a config path")
	}
	t0 := time.Now()
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("startContext err = %v, want context.Canceled", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("startContext did not abort after context cancellation")
	}
	if d := time.Since(t0); d >= spoofStartupTimeout {
		t.Fatalf("cancelled spoof start took %v, want less than the %v startup timeout", d, spoofStartupTimeout)
	}
	if m.IsRunning() {
		t.Fatal("spoof manager still reports running after cancelled start")
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("temp spoof config %s still present after cancelled start (err=%v)", cfgPath, err)
	}
}
