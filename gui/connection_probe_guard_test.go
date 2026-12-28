package main

import (
	"errors"
	"testing"
	"time"
)

// TestCountryMeasureDefersThrowawayWhileAnyConnectionLive: while any
// connection is running (even an ordinary profile with no opaque row
// active), the background country pass must not spawn throwaway Aether or
// SNI-spoofing engines beside it. The skipped profiles keep no cooldown
// marker and are measured on the next pass after the connection is gone.
func TestCountryMeasureDefersThrowawayWhileAnyConnectionLive(t *testing.T) {
	withElevated(t, true)
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		switch p.Address {
		case "203.0.113.110", "203.0.113.111":
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		}
		return false, nil
	})
	calls := 0
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		calls++
		if p.Protocol == "aether" {
			return &IPTestResult{IP: "203.0.113.110"}, nil
		}
		return &IPTestResult{IP: "203.0.113.111"}, nil
	})
	withCountryMeasureTiming(t, 0, time.Hour)

	a := newGeoTestApp(t)
	for _, p := range []Profile{
		{ID: "aeth-live-defer", Name: "aeth-live-defer", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"}},
		{ID: "spoof-live-defer", Name: "spoof-live-defer", Core: CoreSpoof, Protocol: "trojan",
			Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
			TLS: true, Network: "ws", ServerName: "www.node.example"},
	} {
		if _, err := a.store.SaveProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	a.cores.mu.Lock()
	a.cores.running = true
	a.cores.activeID = "ordinary-live"
	a.cores.mu.Unlock()
	t.Cleanup(func() {
		a.cores.mu.Lock()
		a.cores.running = false
		a.cores.mu.Unlock()
	})

	res := a.measureOpaqueCountries(nil, "test", false, true, nil)
	if calls != 0 || res.attempted != 0 || res.busy != 2 || res.failed != 0 || res.updated != 0 {
		t.Fatalf("connected pass = %+v calls=%d, want 0 attempted / 2 busy / 0 failed", res, calls)
	}
	for _, id := range []string{"aeth-live-defer", "spoof-live-defer"} {
		got, _ := a.store.GetProfile(id)
		if got.CountryCode != "" || got.CountryProbeAt != nil {
			t.Fatalf("%s while connected = code %q probeAt %v, want blank with no cooldown marker",
				id, got.CountryCode, got.CountryProbeAt)
		}
	}

	a.cores.mu.Lock()
	a.cores.running = false
	a.cores.mu.Unlock()
	res = a.measureOpaqueCountries(nil, "test", false, true, nil)
	if calls != 2 || res.attempted != 2 || res.updated != 2 || res.busy != 0 || res.failed != 0 {
		t.Fatalf("disconnected pass = %+v calls=%d, want 2 attempted / 2 updated", res, calls)
	}
	for _, id := range []string{"aeth-live-defer", "spoof-live-defer"} {
		got, _ := a.store.GetProfile(id)
		if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryProbeAt == nil {
			t.Fatalf("%s after disconnect = (%q, %q, probe %v), want IR/Iran with marker",
				id, got.CountryCode, got.CountryName, got.CountryProbeAt)
		}
	}
}

// TestEphemeralProbeRefusesSpoofEngineWhileConnected: a throwaway
// SNI-spoofing engine must never be spawned beside a live connection;
// probing another spoof profile while connected returns the busy sentinel
// before any engine starts.
func TestEphemeralProbeRefusesSpoofEngineWhileConnected(t *testing.T) {
	t.Cleanup(clearSpoofFrontPort)
	clearSpoofFrontPort()
	logs := make(chan LogEntry, 128)
	cm := NewCoreManager(
		NewSingBoxManager("missing-core.exe", logs),
		NewXrayManager("missing-xray.exe", "", logs),
	)
	cm.SetSpoofManager(NewSpoofManager(logs))
	cm.mu.Lock()
	cm.running = true
	cm.activeID = "live-profile"
	cm.mu.Unlock()
	t.Cleanup(func() {
		cm.mu.Lock()
		cm.running = false
		cm.mu.Unlock()
	})

	profile := &Profile{
		ID: "spoof-other", Name: "spoof-other", Core: CoreSpoof,
		Protocol: "trojan", Address: "127.0.0.1", Port: 40443,
		IDOrPassword: "pw", TLS: true, Network: "ws", ServerName: "www.node.example",
	}
	settings := DefaultSettings()
	settings.SNISelectedIP = "127.0.0.1"
	settings.SNISelectedSNI = "decoy.example.test"
	_, err := cm.EphemeralURLTest(profile, settings, "http://127.0.0.1:1/", 3000, probeOwnerProxies)
	if !errors.Is(err, errSpoofProbeBusy) {
		t.Fatalf("spoof probe while connected err = %v, want errSpoofProbeBusy", err)
	}
	if cm.SpoofManager().IsRunning() {
		t.Fatal("spoof engine running after a refused probe")
	}
}

// TestEphemeralProbeRefusesAetherEngineWhileConnected: a throwaway Aether
// engine shares the WARP identity files with the machine's live socket, so
// probing a different Aether profile while any connection is live returns
// the busy sentinel before spawning aether.exe.
func TestEphemeralProbeRefusesAetherEngineWhileConnected(t *testing.T) {
	cm := &CoreManager{aetherMgr: NewAetherManager(nil), running: true, activeID: "live-profile"}
	profile := &Profile{
		ID: "aeth-other", Name: "aeth-other", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
	}
	_, err := cm.EphemeralIPTest(profile, DefaultSettings(), 3000, probeOwnerProxies)
	if !errors.Is(err, errLiveProbeBusy) {
		t.Fatalf("aether probe while connected err = %v, want errLiveProbeBusy", err)
	}
}

// TestLiveStartExcludesThrowawayEngineGate: Start holds the exclusive side
// of liveGate (and marks itself starting from the very beginning), so a
// throwaway spoof/Aether engine cannot slip in while a live connection is
// being raised. Once Start returns, an idle gate can be taken again.
func TestLiveStartExcludesThrowawayEngineGate(t *testing.T) {
	m := NewCoreManager(nil, nil)
	m.mu.Lock()
	m.starting = 1
	m.mu.Unlock()
	if _, err := m.tryHoldThrowawayEngine(); !errors.Is(err, errLiveProbeBusy) {
		t.Fatalf("gate while Start is starting = %v, want errLiveProbeBusy", err)
	}
	m.mu.Lock()
	m.starting = 0
	m.mu.Unlock()

	// A Start blocked on the exclusive gate waits until the throwaway
	// engine releases, and once Start begins its starting counter rejects
	// new probes before they even reach the gate.
	release, err := m.tryHoldThrowawayEngine()
	if err != nil {
		t.Fatalf("idle gate: %v", err)
	}
	entered := make(chan struct{})
	m.startHook = func() { close(entered) }
	startErr := make(chan error, 1)
	profile := &Profile{ID: "bad", Name: "bad", Core: CoreSingBox, RawOutbound: "{not-json"}
	go func() { startErr <- m.Start(profile, DefaultSettings()) }()
	select {
	case <-entered:
		release()
		t.Fatal("Start entered while a throwaway engine still held the gate")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not proceed after the throwaway engine released the gate")
	}
	select {
	case <-startErr:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return")
	}
	// After Start finished (it failed on the bad profile), the gate is free
	// and the starting counter is back to zero.
	release2, err := m.tryHoldThrowawayEngine()
	if err != nil {
		t.Fatalf("gate after Start returned: %v", err)
	}
	release2()
}
