package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func withOpaqueEgressProbeSeam(t *testing.T, fn func(*App, *Profile, Settings) (*IPTestResult, error)) {
	t.Helper()
	old := opaqueEgressProbe
	t.Cleanup(func() { opaqueEgressProbe = old })
	opaqueEgressProbe = fn
}

func withCountryMeasureTiming(t *testing.T, startup, retryAfter time.Duration) {
	t.Helper()
	oldStartup, oldRetry := countryMeasureStartupDelay, countryMeasureRetryAfter
	countryMeasureStartupDelay = startup
	countryMeasureRetryAfter = retryAfter
	t.Cleanup(func() {
		countryMeasureStartupDelay = oldStartup
		countryMeasureRetryAfter = oldRetry
	})
}

func waitForCountryCondition(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestCountryMeasurementWorkerStampsOpaqueProfiles: the background worker
// measures Aether and SNI-spoofing profiles through throwaway cores and
// stamps their real egress country even with GeoIPAutoDetect off, skips
// already-flagged opaque profiles and ordinary profiles, and persists the
// attempt marker as runtime state.
func TestCountryMeasurementWorkerStampsOpaqueProfiles(t *testing.T) {
	withElevated(t, true)
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		switch p.Address {
		case "203.0.113.55":
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		case "203.0.113.56":
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		}
		return false, nil
	})
	var mu sync.Mutex
	var probed []string
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		mu.Lock()
		probed = append(probed, p.Name)
		mu.Unlock()
		switch p.Name {
		case "aeth-measure":
			return &IPTestResult{IP: "203.0.113.55", CC: "US", Country: "United States"}, nil
		case "spoof-measure":
			return &IPTestResult{IP: "203.0.113.56", CC: "US", Country: "United States"}, nil
		}
		return nil, fmt.Errorf("unexpected profile probe %q", p.Name)
	})
	withCountryMeasureTiming(t, 0, time.Hour)

	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.GeoIPAutoDetect = false
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := store.SaveProfile(Profile{
		ID: "aeth-measure", Name: "aeth-measure", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveProfile(Profile{
		ID: "spoof-measure", Name: "spoof-measure", Core: CoreSpoof, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveProfile(Profile{
		ID: "aeth-flagged", Name: "aeth-flagged", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.68", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
		CountryCode: "US", CountryName: "United States", CountryAt: &old,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveProfile(Profile{
		ID: "plain", Name: "plain", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
		CountryCode: "US", CountryName: "United States", CountryAt: &old,
	}); err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 256))
	app.StartCountryMeasurementWorker()
	t.Cleanup(app.StopCountryMeasurementWorker)

	waitForCountryCondition(t, 5*time.Second, "opaque profiles stamped", func() bool {
		a, okA := store.GetProfile("aeth-measure")
		sp, okS := store.GetProfile("spoof-measure")
		return okA && okS && a.CountryCode == "IR" && sp.CountryCode == "IR"
	})
	mu.Lock()
	gotProbed := append([]string(nil), probed...)
	mu.Unlock()
	if len(gotProbed) != 2 {
		t.Fatalf("probed profiles = %v, want exactly the two unflagged opaque profiles", gotProbed)
	}
	for _, id := range []string{"aeth-measure", "spoof-measure"} {
		p, _ := store.GetProfile(id)
		if p.CountryCode != "IR" || p.CountryName != "Iran" || p.CountryAt == nil {
			t.Fatalf("%s country = (%q, %q, %v), want IR/Iran with timestamp",
				id, p.CountryCode, p.CountryName, p.CountryAt)
		}
		if p.CountryProbeAt == nil {
			t.Fatalf("%s CountryProbeAt = nil, want recorded attempt", id)
		}
	}
	flagged, _ := store.GetProfile("aeth-flagged")
	if flagged.CountryCode != "US" || flagged.CountryProbeAt != nil {
		t.Fatalf("already-flagged opaque changed: %+v", flagged)
	}
	plain, _ := store.GetProfile("plain")
	if plain.CountryCode != "US" || plain.CountryName != "United States" || plain.CountryAt == nil || !plain.CountryAt.Equal(old) {
		t.Fatalf("ordinary profile changed: %+v", plain)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	state, exists, err := readConfigState(store.statePath)
	if err != nil || !exists {
		t.Fatalf("readConfigState = exists=%v err=%v", exists, err)
	}
	if r := state.Profiles["aeth-measure"]; r.CountryProbeAt == nil || r.CountryCode != "IR" {
		t.Fatalf("persisted aeth-measure runtime = %+v, want IR and probe timestamp", r)
	}
}

// TestCountryMeasureActiveProfileUsesLiveProbe: when an opaque profile is
// the active running connection, it is measured through the live local
// proxy (never a throwaway engine that would fight it) and ordered before
// the other opaque profiles. Non-active opaque profiles are deferred while
// any connection is live, without burning their failure cooldown, and are
// measured on the next pass once the connection is gone.
func TestCountryMeasureActiveProfileUsesLiveProbe(t *testing.T) {
	withElevated(t, true)
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		switch p.Address {
		case "203.0.113.60":
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		case "203.0.113.61":
			p.CountryCode, p.CountryName = "DE", "Germany"
			return true, nil
		}
		return false, nil
	})
	var order []string
	withEgressProbeSeam(t, func(*App) *IPTestResult {
		order = append(order, "live")
		return &IPTestResult{IP: "203.0.113.60", CC: "IR", Country: "Iran"}
	})
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		order = append(order, p.ID)
		return &IPTestResult{IP: "203.0.113.61", CC: "DE", Country: "Germany"}, nil
	})
	withCountryMeasureTiming(t, 0, time.Hour)

	a := newGeoTestApp(t)
	active, err := a.store.SaveProfile(Profile{
		ID: "active-aeth", Name: "active-aeth", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.SaveProfile(Profile{
		ID: "other-spoof", Name: "other-spoof", Core: CoreSpoof, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
	}); err != nil {
		t.Fatal(err)
	}
	a.cores.mu.Lock()
	a.cores.running = true
	a.cores.activeCore = CoreSingBox
	a.cores.activeID = active.ID
	a.cores.mu.Unlock()
	t.Cleanup(func() {
		a.cores.mu.Lock()
		a.cores.running = false
		a.cores.mu.Unlock()
	})

	res := a.measureOpaqueCountries(nil, "test", false, true, nil)
	if res.attempted != 1 || res.updated != 1 || res.failed != 0 || res.busy != 1 {
		t.Fatalf("measure while connected = %+v, want 1 attempted / 1 updated / 1 busy", res)
	}
	if len(order) != 1 || order[0] != "live" {
		t.Fatalf("probe order while connected = %v, want [live] only", order)
	}
	got, _ := a.store.GetProfile(active.ID)
	if got.CountryCode != "IR" || got.CountryName != "Iran" {
		t.Fatalf("active country = (%q, %q), want IR/Iran", got.CountryCode, got.CountryName)
	}
	other, _ := a.store.GetProfile("other-spoof")
	if other.CountryCode != "" || other.CountryProbeAt != nil {
		t.Fatalf("deferred spoof profile = code %q probeAt %v, want blank with no cooldown marker",
			other.CountryCode, other.CountryProbeAt)
	}

	// Once the connection is gone the deferred profile is measured.
	a.cores.mu.Lock()
	a.cores.running = false
	a.cores.mu.Unlock()
	res = a.measureOpaqueCountries(nil, "test", false, true, nil)
	if res.attempted != 1 || res.updated != 1 || res.failed != 0 || res.busy != 0 {
		t.Fatalf("measure after disconnect = %+v, want 1 attempted / 1 updated", res)
	}
	if len(order) != 2 || order[0] != "live" || order[1] != "other-spoof" {
		t.Fatalf("probe order = %v, want [live other-spoof]", order)
	}
	other, _ = a.store.GetProfile("other-spoof")
	if other.CountryCode != "DE" || other.CountryName != "Germany" || other.CountryProbeAt == nil {
		t.Fatalf("deferred spoof profile after disconnect = (%q, %q, probe %v), want DE/Germany with marker",
			other.CountryCode, other.CountryName, other.CountryProbeAt)
	}
}

// TestCountryMeasureRetryThrottleAndBusy: a failed measurement records the
// attempt timestamp and throttles immediate retries; an Aether "busy"
// probe is retried later without consuming the failure cooldown.
func TestCountryMeasureRetryThrottleAndBusy(t *testing.T) {
	t.Run("failure throttle and cooldown retry", func(t *testing.T) {
		attempts := 0
		withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
			attempts++
			return nil, errors.New("dial failed")
		})
		withCountryMeasureTiming(t, 0, time.Hour)
		a := newGeoTestApp(t)
		p, err := a.store.SaveProfile(Profile{
			ID: "aeth-fail", Name: "aeth-fail", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := a.measureOpaqueCountries(nil, "test", false, true, nil)
		if res.attempted != 1 || res.failed != 1 || res.marked != 1 || res.nextWait <= 0 {
			t.Fatalf("first pass = %+v, want 1 attempted / 1 failed / marker / retry wait", res)
		}
		got, _ := a.store.GetProfile(p.ID)
		if got.CountryCode != "" || got.CountryProbeAt == nil {
			t.Fatalf("after failure = code %q probeAt %v, want blank with marker", got.CountryCode, got.CountryProbeAt)
		}
		res = a.measureOpaqueCountries(nil, "test", false, true, nil)
		if res.attempted != 0 || attempts != 1 || res.nextWait <= 0 {
			t.Fatalf("throttled pass = %+v attempts=%d, want 0 attempted with nextWait", res, attempts)
		}
		// Once the cooldown has elapsed the same profile is retried.
		past := time.Now().Add(-2 * time.Hour)
		a.store.UpdateProfileCountryProbeAt(p.ID, &past)
		res = a.measureOpaqueCountries(nil, "test", false, true, nil)
		if res.attempted != 1 || attempts != 2 {
			t.Fatalf("after cooldown = %+v attempts=%d, want retry", res, attempts)
		}
	})

	t.Run("busy retry does not set marker", func(t *testing.T) {
		attempts := 0
		withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
			attempts++
			return nil, errAetherProbeBusy
		})
		withCountryMeasureTiming(t, 0, time.Hour)
		a := newGeoTestApp(t)
		p, err := a.store.SaveProfile(Profile{
			ID: "aeth-busy", Name: "aeth-busy", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := a.measureOpaqueCountries(nil, "test", false, true, nil)
		if res.attempted != 1 || res.busy != 1 || res.failed != 0 || res.nextWait != 0 {
			t.Fatalf("busy pass = %+v, want 1 busy without retry cooldown", res)
		}
		got, _ := a.store.GetProfile(p.ID)
		if got.CountryProbeAt != nil {
			t.Fatalf("busy set CountryProbeAt = %v, want nil", got.CountryProbeAt)
		}
		res = a.measureOpaqueCountries(nil, "test", false, true, nil)
		if res.attempted != 1 || attempts != 2 {
			t.Fatalf("second busy pass = %+v attempts=%d, want immediate retry", res, attempts)
		}
	})
}

// TestSaveProfileClearsCountryProbeMarkerOnTargetChange: moving an opaque
// profile to a different target clears both its stale flag and probe
// cooldown marker even though the runtime sidecar merges old fields.
func TestSaveProfileClearsCountryProbeMarkerOnTargetChange(t *testing.T) {
	withCountryLookupSeam(t, func(*App, *Profile) (bool, error) { return false, nil })
	a := newGeoTestApp(t)
	p, err := a.store.SaveProfile(Profile{
		ID: "aeth-move", Name: "aeth-move", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !a.store.UpdateProfileCountry(p.ID, "IR", "Iran", &at) {
		t.Fatal("seed country failed")
	}
	if !a.store.UpdateProfileCountryProbeAt(p.ID, &at) {
		t.Fatal("seed probe timestamp failed")
	}
	if err := a.store.Flush(); err != nil {
		t.Fatal(err)
	}
	cur, _ := a.store.GetProfile(p.ID)
	cur.Address = "162.159.192.99"
	saved, err := a.SaveProfile(cur)
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	assertNoCountry(t, "moved Aether", saved)
	if saved.CountryProbeAt != nil {
		t.Fatalf("save returned CountryProbeAt = %v, want cleared", saved.CountryProbeAt)
	}
	stored, _ := a.store.GetProfile(p.ID)
	assertNoCountry(t, "stored moved Aether", stored)
	if stored.CountryProbeAt != nil {
		t.Fatalf("stored CountryProbeAt = %v, want cleared", stored.CountryProbeAt)
	}
}

// TestCountryMeasureTargetedAndForce: a targeted pass touches only the
// requested profile, and force re-measures even an already-flagged profile.
func TestCountryMeasureTargetedAndForce(t *testing.T) {
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		switch p.Address {
		case "203.0.113.70":
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		case "203.0.113.71":
			p.CountryCode, p.CountryName = "DE", "Germany"
			return true, nil
		}
		return false, nil
	})
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		if p.ID == "one" {
			return &IPTestResult{IP: "203.0.113.70"}, nil
		}
		return &IPTestResult{IP: "203.0.113.71"}, nil
	})
	withCountryMeasureTiming(t, 0, time.Hour)
	a := newGeoTestApp(t)
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, p := range []Profile{
		{ID: "one", Name: "one", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
			CountryCode: "US", CountryName: "United States", CountryAt: &old},
		{ID: "two", Name: "two", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.68", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
			CountryCode: "US", CountryName: "United States", CountryAt: &old},
	} {
		if _, err := a.store.SaveProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	res := a.measureOpaqueCountries(nil, "test", false, false, map[string]bool{"one": true})
	if res.attempted != 0 {
		t.Fatalf("normal targeted pass with flagged profile attempted %d, want 0", res.attempted)
	}
	res = a.measureOpaqueCountries(nil, "test", true, false, map[string]bool{"one": true})
	if res.attempted != 1 || res.updated != 1 {
		t.Fatalf("forced targeted pass = %+v, want 1 attempted / 1 updated", res)
	}
	one, _ := a.store.GetProfile("one")
	if one.CountryCode != "IR" || one.CountryName != "Iran" {
		t.Fatalf("forced one country = (%q, %q), want IR/Iran", one.CountryCode, one.CountryName)
	}
	two, _ := a.store.GetProfile("two")
	if two.CountryCode != "US" || two.CountryName != "United States" {
		t.Fatalf("unrequested two changed: (%q, %q), want US/United States", two.CountryCode, two.CountryName)
	}
}

// TestCountryMeasurementWorkerKickedBySaveAndDetectCountry: saving a new
// opaque profile queues it automatically, and an explicit DetectCountry on
// an opaque profile forces a fresh measurement that overrides its flag.
func TestCountryMeasurementWorkerKickedBySaveAndDetectCountry(t *testing.T) {
	var mu sync.Mutex
	country := "IR"
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		if p.Address != "203.0.113.80" {
			return false, nil
		}
		mu.Lock()
		code := country
		mu.Unlock()
		p.CountryCode = code
		if code == "IR" {
			p.CountryName = "Iran"
		} else {
			p.CountryName = "Germany"
		}
		return true, nil
	})
	probeCalls := 0
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		mu.Lock()
		code := country
		mu.Unlock()
		probeCalls++
		return &IPTestResult{IP: "203.0.113.80", CC: code}, nil
	})
	withCountryMeasureTiming(t, 0, time.Hour)
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.GeoIPAutoDetect = false
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 256))
	app.StartCountryMeasurementWorker()
	t.Cleanup(app.StopCountryMeasurementWorker)

	saved, err := app.SaveProfile(Profile{
		Name: "aeth-kick", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
	})
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	waitForCountryCondition(t, 5*time.Second, "saved profile measured", func() bool {
		p, ok := store.GetProfile(saved.ID)
		return ok && p.CountryCode == "IR"
	})
	mu.Lock()
	country = "DE"
	mu.Unlock()
	if _, err := app.DetectCountry(saved.ID); err != nil {
		t.Fatalf("DetectCountry: %v", err)
	}
	waitForCountryCondition(t, 5*time.Second, "explicit re-detect override", func() bool {
		p, ok := store.GetProfile(saved.ID)
		return ok && p.CountryCode == "DE"
	})
	mu.Lock()
	calls := probeCalls
	mu.Unlock()
	if calls != 2 {
		t.Fatalf("probe calls = %d, want 2 (save kick + forced re-detect)", calls)
	}
}

// TestCountryMeasurementWorkerRetriesAfterCooldown: when a background pass
// fails, the worker's retry timer wakes it again after the failure cooldown
// even though no new save/import/connect kick arrived.
func TestCountryMeasurementWorkerRetriesAfterCooldown(t *testing.T) {
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		if p.Address != "203.0.113.90" {
			return false, nil
		}
		p.CountryCode, p.CountryName = "IR", "Iran"
		return true, nil
	})
	var mu sync.Mutex
	attempts := 0
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if n == 1 {
			return nil, errors.New("temporary dial failure")
		}
		return &IPTestResult{IP: "203.0.113.90"}, nil
	})
	oldBusy := countryMeasureBusyRetry
	countryMeasureBusyRetry = 20 * time.Millisecond
	t.Cleanup(func() { countryMeasureBusyRetry = oldBusy })
	withCountryMeasureTiming(t, 0, 40*time.Millisecond)

	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.GeoIPAutoDetect = false
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	saved, err := store.SaveProfile(Profile{
		ID: "aeth-retry", Name: "aeth-retry", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 256))
	app.StartCountryMeasurementWorker()
	t.Cleanup(app.StopCountryMeasurementWorker)

	waitForCountryCondition(t, 2*time.Second, "retry timer to measure profile", func() bool {
		p, ok := store.GetProfile(saved.ID)
		return ok && p.CountryCode == "IR"
	})
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts < 2 {
		t.Fatalf("probe attempts = %d, want at least 2 (failed pass + cooldown retry)", gotAttempts)
	}
}

// TestCountryMeasureUnelevatedSpoofSkipsWithoutCooldown: a throwaway
// WinDivert engine cannot start in an unelevated process. The worker must
// not spawn it or burn the long failure cooldown; it counts the profile as
// busy so it is retried later (after startup elevation or relaunch), while
// an elevated run measures it normally.
func TestCountryMeasureUnelevatedSpoofSkipsWithoutCooldown(t *testing.T) {
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		if p.Address != "203.0.113.95" {
			return false, nil
		}
		p.CountryCode, p.CountryName = "IR", "Iran"
		return true, nil
	})
	calls := 0
	withOpaqueEgressProbeSeam(t, func(a *App, p *Profile, s Settings) (*IPTestResult, error) {
		calls++
		return &IPTestResult{IP: "203.0.113.95"}, nil
	})
	withCountryMeasureTiming(t, 0, time.Hour)

	a := newGeoTestApp(t)
	seed, err := a.store.SaveProfile(Profile{
		ID: "spoof-gate", Name: "spoof-gate", Core: CoreSpoof, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
	})
	if err != nil {
		t.Fatal(err)
	}

	withElevated(t, false)
	res := a.measureOpaqueCountries(nil, "test", false, true, nil)
	if calls != 0 {
		t.Fatalf("probe calls unelevated = %d, want 0", calls)
	}
	if res.attempted != 0 || res.busy != 1 || res.failed != 0 {
		t.Fatalf("unelevated spoof pass = %+v, want 0 attempted / 1 busy / 0 failed", res)
	}
	got, _ := a.store.GetProfile(seed.ID)
	if got.CountryCode != "" || got.CountryProbeAt != nil {
		t.Fatalf("unelevated spoof profile = code %q probeAt %v, want blank with no cooldown marker",
			got.CountryCode, got.CountryProbeAt)
	}

	withElevated(t, true)
	res = a.measureOpaqueCountries(nil, "test", false, true, nil)
	if calls != 1 || res.attempted != 1 || res.updated != 1 || res.busy != 0 {
		t.Fatalf("elevated spoof pass = %+v calls=%d, want 1 attempted / 1 updated / 1 call", res, calls)
	}
	got, _ = a.store.GetProfile(seed.ID)
	if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryProbeAt == nil {
		t.Fatalf("elevated spoof country = (%q, %q, probe %v), want IR/Iran with attempt marker",
			got.CountryCode, got.CountryName, got.CountryProbeAt)
	}
}

// TestLoadCountryModel2ClearsStaleOpaqueProbeCooldown: state written by the
// previous country model (before startup auto-elevation existed) persisted
// probe-failure markers for unelevated SNI-spoofing probes. Loading it must
// clear those markers on opaque profiles so the elevated worker retries
// immediately, while leaving ordinary-profile runtime state untouched.
func TestLoadCountryModel2ClearsStaleOpaqueProbeCooldown(t *testing.T) {
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Profile{
		{ID: "spoof-v1", Name: "spoof-v1", Core: CoreSpoof, Protocol: "trojan",
			Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
			TLS: true, Network: "ws", ServerName: "www.node.example"},
		{ID: "aeth-v1", Name: "aeth-v1", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"}},
		{ID: "plain-v1", Name: "plain-v1", Core: CoreSingBox, Protocol: "vless",
			Address: "185.51.200.2", Port: 443,
			IDOrPassword: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"},
	} {
		if _, err := store.SaveProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	state := `{"version":1,"countryModel":1,"profiles":{` +
		`"spoof-v1":{"countryProbeAt":"2026-12-27T04:04:31Z"},` +
		`"aeth-v1":{"countryProbeAt":"2026-12-27T04:04:32Z"},` +
		`"plain-v1":{"countryCode":"US","countryName":"United States","countryAt":"2026-01-01T00:00:00Z","countryProbeAt":"2026-12-27T04:04:33Z"}}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"spoof-v1", "aeth-v1"} {
		p, ok := reopened.GetProfile(id)
		if !ok {
			t.Fatalf("profile %s vanished", id)
		}
		if p.CountryProbeAt != nil {
			t.Fatalf("%s CountryProbeAt = %v on model 1 load, want cleared", id, p.CountryProbeAt)
		}
	}
	plain, ok := reopened.GetProfile("plain-v1")
	if !ok || plain.CountryCode != "US" || plain.CountryProbeAt == nil {
		t.Fatalf("ordinary profile after migration = %+v (ok=%v), want US and probe marker preserved", plain, ok)
	}
	persisted, exists, err := readConfigState(filepath.Join(dir, "state.json"))
	if err != nil || !exists {
		t.Fatalf("readConfigState = exists=%v err=%v", exists, err)
	}
	if persisted.CountryModel != countryModelEgress {
		t.Fatalf("persisted CountryModel = %d, want %d", persisted.CountryModel, countryModelEgress)
	}
	if r := persisted.Profiles["spoof-v1"]; r.CountryProbeAt != nil {
		t.Fatalf("persisted spoof-v1 still has probe marker %v", r.CountryProbeAt)
	}
}

// TestAppVueReloadsProfilesOnCountryEvent: background flag stamps emit
// nekogo:profiles-changed, and the frontend must reload the profiles store
// on that event so flags appear without a manual refresh.
func TestAppVueReloadsProfilesOnCountryEvent(t *testing.T) {
	data, err := os.ReadFile("frontend/src/App.vue")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	idx := strings.Index(src, "nekogo:profiles-changed")
	if idx < 0 {
		t.Fatal("App.vue does not bind nekogo:profiles-changed")
	}
	tail := src[idx:]
	if !strings.Contains(tail, "profiles.load()") {
		t.Fatal("nekogo:profiles-changed handler does not reload profiles.load()")
	}
}
