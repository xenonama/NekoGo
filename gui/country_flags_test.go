package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// withCountryLookupSeam swaps the GeoIP lookup seam for one test and
// restores it afterwards.
func withCountryLookupSeam(t *testing.T, fn func(*App, *Profile) (bool, error)) {
	t.Helper()
	old := countryLookup
	t.Cleanup(func() { countryLookup = old })
	countryLookup = fn
}

// withEgressProbeSeam swaps the connect-time egress probe seam for one
// test and restores it afterwards.
func withEgressProbeSeam(t *testing.T, fn func(*App) *IPTestResult) {
	t.Helper()
	old := egressCountryProbe
	t.Cleanup(func() { egressCountryProbe = old })
	egressCountryProbe = fn
}

// withIPTestProbeSeam swaps the active-core IP test seam for one test and
// restores it afterwards.
func withIPTestProbeSeam(t *testing.T, fn func(*App, *Profile, Settings) (*IPTestResult, error)) {
	t.Helper()
	old := ipTestProbe
	t.Cleanup(func() { ipTestProbe = old })
	ipTestProbe = fn
}

// setSNISelectionForTest replaces the pinned pair and checked lists so a
// spoof host derivation test controls exactly what spoofPinIP/SNI return.
func setSNISelectionForTest(t *testing.T, store *ConfigStore, ip, sni string) {
	t.Helper()
	if err := store.UpdateSNI(func(s *Settings) {
		s.SNISelectedIP = ip
		s.SNISelectedSNI = sni
		s.SNIIPs = nil
		s.SNISNIs = nil
	}); err != nil {
		t.Fatalf("UpdateSNI: %v", err)
	}
}

func assertNoCountry(t *testing.T, what string, p Profile) {
	t.Helper()
	if p.CountryCode != "" || p.CountryName != "" || p.CountryAt != nil {
		t.Fatalf("%s country = (%q, %q, %v), want unflagged", what, p.CountryCode, p.CountryName, p.CountryAt)
	}
}

// TestSaveProfileLeavesOpaqueProfileKindsUnflaggedUntilMeasured: Aether
// and SNI-spoofing profiles exit where the tunnel/origin lands, not at the
// dialled Cloudflare front, so save/import/generation must not stamp them
// from the endpoint. Ordinary profiles keep their immediate endpoint flag.
func TestSaveProfileLeavesOpaqueProfileKindsUnflaggedUntilMeasured(t *testing.T) {
	var seen []string
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		seen = append(seen, p.Address)
		p.CountryCode, p.CountryName = "US", "United States"
		return true, nil
	})
	a := newGeoTestApp(t)
	setSNISelectionForTest(t, a.store, "198.51.100.23", "pinned.example.net")

	twoHop, err := a.SaveProfile(Profile{
		Name: "aether-two-hop", Core: CoreSingBox, Protocol: "aether",
		Aether: aetherSettings{
			Protocol: "gool",
			WiwOuter: "162.159.192.4:443",
			WiwInner: "162.159.192.5:443",
		},
	})
	if err != nil {
		t.Fatalf("SaveProfile(aether two-hop): %v", err)
	}
	assertNoCountry(t, "two-hop Aether save", twoHop)

	single, err := a.SaveProfile(Profile{
		Name: "aether-single", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177,
		Aether: aetherSettings{Protocol: "wg", Transport: "h3"},
	})
	if err != nil {
		t.Fatalf("SaveProfile(aether single): %v", err)
	}
	assertNoCountry(t, "single Aether save", single)

	spoof, err := a.SaveProfile(Profile{
		Name: "spoof-pinned", Core: CoreSpoof, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
		Host: "www.node.example",
	})
	if err != nil {
		t.Fatalf("SaveProfile(spoof): %v", err)
	}
	assertNoCountry(t, "pinned spoof save", spoof)

	// Spoof generator goes through SaveProfile: generated profiles also
	// stay unflagged until measured.
	src, err := a.store.SaveProfile(Profile{
		Name: "gen-source", Core: CoreSingBox, Protocol: "vless",
		Address: "104.16.1.1", Port: 443,
		IDOrPassword: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		TLS:          true, Network: "ws", Path: "/ws",
		ServerName: "www.node.example", Host: "www.node.example",
	})
	if err != nil {
		t.Fatalf("seed source: %v", err)
	}
	generated, err := a.GenerateSpoofProfile(src.ID, "Generated")
	if err != nil {
		t.Fatalf("GenerateSpoofProfile: %v", err)
	}
	if generated.Core != CoreSpoof || generated.Address != "127.0.0.1" {
		t.Fatalf("generated profile = core %v address %q, want CoreSpoof/127.0.0.1", generated.Core, generated.Address)
	}
	assertNoCountry(t, "generated spoof profile", generated)
	if len(seen) != 0 {
		t.Fatalf("opaque saves looked up endpoint hosts %v, want none", seen)
	}

	// Batch imports use the same policy.
	imp := newGeoTestApp(t)
	setSNISelectionForTest(t, imp.store, "198.51.100.23", "pinned.example.net")
	imported, bad, failed, issues := imp.saveImportedProfiles([]Profile{
		{
			Name: "import-aether", Core: CoreSingBox, Protocol: "aether",
			Aether: aetherSettings{
				Protocol: "mim",
				WiwOuter: "162.159.192.7:443",
				WiwInner: "162.159.192.8:443",
			},
		},
		{
			Name: "import-spoof", Core: CoreSpoof, Protocol: "trojan",
			Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
			TLS: true, Network: "ws", ServerName: "www.import.example",
			Host: "www.import.example",
		},
	}, map[string]bool{})
	if len(imported) != 2 || bad != 0 || failed || len(issues) != 0 {
		t.Fatalf("import result: saved=%d bad=%d failed=%v issues=%v", len(imported), bad, failed, issues)
	}
	for _, p := range imported {
		assertNoCountry(t, "imported "+p.Name, p)
	}
	if len(seen) != 0 {
		t.Fatalf("opaque imports looked up endpoint hosts %v, want none", seen)
	}

	// Ordinary profiles still resolve their endpoint country immediately.
	seen = seen[:0]
	ordinary, err := a.SaveProfile(Profile{
		Name: "ordinary", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
	})
	if err != nil {
		t.Fatalf("SaveProfile(ordinary): %v", err)
	}
	if ordinary.CountryCode != "US" || ordinary.CountryName != "United States" || ordinary.CountryAt == nil {
		t.Fatalf("ordinary country = (%q, %q, %v), want US/United States with timestamp",
			ordinary.CountryCode, ordinary.CountryName, ordinary.CountryAt)
	}
	if len(seen) != 1 || seen[0] != "185.51.200.2" {
		t.Fatalf("ordinary lookup hosts = %v, want [185.51.200.2]", seen)
	}
}

// TestSpoofUseProfileClearsMeasuredCountry: switching an old profile to
// CoreSpoof changes its dial target; the old flag must not survive the
// switch and the new opaque profile must not be endpoint-stamped.
func TestSpoofUseProfileClearsMeasuredCountry(t *testing.T) {
	calls := 0
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		calls++
		p.CountryCode, p.CountryName = "NL", "Netherlands"
		return true, nil
	})
	a := newGeoTestApp(t)
	setSNISelectionForTest(t, a.store, "", "")
	now := time.Now().Add(-time.Hour)
	seeded, err := a.store.SaveProfile(Profile{
		Name: "loop-switch", Core: CoreSingBox, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
		Path: "/ws", CountryCode: "NL", CountryName: "Netherlands", CountryAt: &now,
	})
	if err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	saved, err := a.SpoofUseProfile(seeded.ID)
	if err != nil {
		t.Fatalf("SpoofUseProfile: %v", err)
	}
	if saved.Core != CoreSpoof {
		t.Fatalf("saved core = %v, want CoreSpoof", saved.Core)
	}
	assertNoCountry(t, "switched spoof profile", saved)
	stored, ok := a.store.GetProfile(seeded.ID)
	if !ok || stored.Core != CoreSpoof {
		t.Fatalf("stored switched profile = %+v (ok=%v), want CoreSpoof", stored, ok)
	}
	assertNoCountry(t, "stored switched spoof profile", stored)
	if calls != 0 {
		t.Fatalf("SpoofUseProfile lookup calls = %d, want 0", calls)
	}
}

// TestSaveProfileClearsMeasuredCountryOnTargetChange: a measured flag is
// kept across unrelated edits, cleared when the dial target changes, and
// never replaced by an endpoint lookup for opaque profile kinds.
func TestSaveProfileClearsMeasuredCountryOnTargetChange(t *testing.T) {
	calls := 0
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		calls++
		p.CountryCode, p.CountryName = "US", "United States"
		return true, nil
	})
	a := newGeoTestApp(t)

	// Aether: measured flag survives rename, dies on outer-hop move.
	aether, err := a.SaveProfile(Profile{
		Name: "aether-measured", Core: CoreSingBox, Protocol: "aether",
		Aether: aetherSettings{
			Protocol: "gool",
			WiwOuter: "162.159.192.4:443",
			WiwInner: "162.159.192.5:443",
		},
	})
	if err != nil {
		t.Fatalf("SaveProfile(aether): %v", err)
	}
	assertNoCountry(t, "new Aether", aether)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !a.store.UpdateProfileCountry(aether.ID, "IR", "Iran", &at) {
		t.Fatal("UpdateProfileCountry(aether) failed")
	}
	if err := a.store.Flush(); err != nil {
		t.Fatal(err)
	}
	cur, ok := a.store.GetProfile(aether.ID)
	if !ok {
		t.Fatal("aether profile vanished")
	}
	cur.Name = "aether-renamed"
	renamed, err := a.SaveProfile(cur)
	if err != nil {
		t.Fatalf("SaveProfile(aether rename): %v", err)
	}
	if renamed.CountryCode != "IR" || renamed.CountryName != "Iran" || renamed.CountryAt == nil {
		t.Fatalf("renamed Aether country = (%q, %q, %v), want preserved IR/Iran",
			renamed.CountryCode, renamed.CountryName, renamed.CountryAt)
	}
	// Changing the exit rule changes where the tunnel lands, so the old
	// measured flag is stale even though the dialled hop is unchanged.
	cur, _ = a.store.GetProfile(aether.ID)
	cur.Aether.ExitLoc = "DE"
	exited, err := a.SaveProfile(cur)
	if err != nil {
		t.Fatalf("SaveProfile(aether exit rule): %v", err)
	}
	assertNoCountry(t, "exit-rule-changed Aether save", exited)
	if !a.store.UpdateProfileCountry(aether.ID, "IR", "Iran", &at) {
		t.Fatal("UpdateProfileCountry(aether after exit change) failed")
	}
	cur, _ = a.store.GetProfile(aether.ID)
	cur.Aether.WiwOuter = "162.159.192.9:443"
	moved, err := a.SaveProfile(cur)
	if err != nil {
		t.Fatalf("SaveProfile(aether moved): %v", err)
	}
	assertNoCountry(t, "moved Aether save", moved)
	stored, ok := a.store.GetProfile(aether.ID)
	if !ok {
		t.Fatal("moved aether profile vanished")
	}
	assertNoCountry(t, "stored moved Aether", stored)

	// CoreSpoof: measured flag survives rename, dies on address change.
	setSNISelectionForTest(t, a.store, "", "")
	spoof, err := a.SaveProfile(Profile{
		Name: "spoof-measured", Core: CoreSpoof, Protocol: "trojan",
		Address: "203.0.113.10", Port: 443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
	})
	if err != nil {
		t.Fatalf("SaveProfile(spoof): %v", err)
	}
	assertNoCountry(t, "new spoof", spoof)
	if !a.store.UpdateProfileCountry(spoof.ID, "IR", "Iran", &at) {
		t.Fatal("UpdateProfileCountry(spoof) failed")
	}
	if err := a.store.Flush(); err != nil {
		t.Fatal(err)
	}
	cur, ok = a.store.GetProfile(spoof.ID)
	if !ok {
		t.Fatal("spoof profile vanished")
	}
	cur.Name = "spoof-renamed"
	renamedSpoof, err := a.SaveProfile(cur)
	if err != nil {
		t.Fatalf("SaveProfile(spoof rename): %v", err)
	}
	if renamedSpoof.CountryCode != "IR" || renamedSpoof.CountryName != "Iran" || renamedSpoof.CountryAt == nil {
		t.Fatalf("renamed spoof country = (%q, %q, %v), want preserved IR/Iran",
			renamedSpoof.CountryCode, renamedSpoof.CountryName, renamedSpoof.CountryAt)
	}
	cur, _ = a.store.GetProfile(spoof.ID)
	cur.Address = "203.0.113.20"
	movedSpoof, err := a.SaveProfile(cur)
	if err != nil {
		t.Fatalf("SaveProfile(spoof moved): %v", err)
	}
	assertNoCountry(t, "moved spoof save", movedSpoof)
	storedSpoof, ok := a.store.GetProfile(spoof.ID)
	if !ok {
		t.Fatal("moved spoof profile vanished")
	}
	assertNoCountry(t, "stored moved spoof", storedSpoof)
	if calls != 0 {
		t.Fatalf("opaque save lookup calls = %d, want 0", calls)
	}
}

// TestDetectCountryAndRefreshSkipOpaqueProfileKinds: manual detection and
// the bulk refresh must not re-stamp Aether / SNI-spoofing flags from
// their endpoints, while ordinary profiles keep working.
func TestDetectCountryAndRefreshSkipOpaqueProfileKinds(t *testing.T) {
	var seen []string
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		seen = append(seen, p.Address)
		if p.Address == "185.51.200.2" {
			if p.CountryCode == "IR" && p.CountryName == "Iran" {
				return false, nil
			}
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		}
		return false, nil
	})
	a := newGeoTestApp(t)
	aether, err := a.store.SaveProfile(Profile{
		ID: "aeth-detect", Name: "aeth", Core: CoreSingBox, Protocol: "aether",
		Address: "162.159.192.67", Port: 4177,
		Aether: aetherSettings{Protocol: "wg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	spoof, err := a.store.SaveProfile(Profile{
		ID: "spoof-detect", Name: "spoof", Core: CoreSpoof, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws", ServerName: "www.node.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := a.store.SaveProfile(Profile{
		ID: "plain-detect", Name: "plain", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{aether.ID, spoof.ID} {
		got, err := a.DetectCountry(id)
		if err != nil {
			t.Fatalf("DetectCountry(%s): %v", id, err)
		}
		assertNoCountry(t, "DetectCountry "+id, *got)
	}
	if len(seen) != 0 {
		t.Fatalf("DetectCountry looked up opaque endpoints %v, want none", seen)
	}

	gotPlain, err := a.DetectCountry(plain.ID)
	if err != nil {
		t.Fatalf("DetectCountry(plain): %v", err)
	}
	if gotPlain.CountryCode != "IR" || gotPlain.CountryName != "Iran" || gotPlain.CountryAt == nil {
		t.Fatalf("plain DetectCountry = (%q, %q, %v), want IR/Iran with timestamp",
			gotPlain.CountryCode, gotPlain.CountryName, gotPlain.CountryAt)
	}
	if len(seen) != 1 || seen[0] != "185.51.200.2" {
		t.Fatalf("DetectCountry hosts = %v, want [185.51.200.2]", seen)
	}

	seen = seen[:0]
	res, err := a.RefreshAllCountries()
	if err != nil {
		t.Fatalf("RefreshAllCountries: %v", err)
	}
	if res.Updated != 0 || res.Failed != 0 || res.Skipped != 3 {
		t.Fatalf("refresh result = %+v, want 0 updated / 0 failed / 3 skipped", res)
	}
	// Only the ordinary profile is looked up again (and skips as unchanged).
	if len(seen) != 1 || seen[0] != "185.51.200.2" {
		t.Fatalf("refresh lookup hosts = %v, want [185.51.200.2]", seen)
	}
	for _, id := range []string{aether.ID, spoof.ID} {
		stored, ok := a.store.GetProfile(id)
		if !ok {
			t.Fatalf("profile %s vanished", id)
		}
		assertNoCountry(t, "refresh "+id, stored)
	}
}

// TestConnectEgressProbeOverridesEndpointCountry: a successful Connect
// measures the real egress through the live local proxy and stamps that
// country, overriding a stale endpoint-derived US flag for both Aether
// and SNI-spoofing profiles. The endpoint host is never looked up.
func TestConnectEgressProbeOverridesEndpointCountry(t *testing.T) {
	newConnectFixture := func(t *testing.T, p Profile) (*App, *ConfigStore, Profile) {
		t.Helper()
		store, err := NewConfigStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s := DefaultSettings()
		s.SystemProxy = false
		if err := store.SaveSettings(s); err != nil {
			t.Fatal(err)
		}
		saved, err := store.SaveProfile(p)
		if err != nil {
			t.Fatal(err)
		}
		app := NewApp(store, make(chan LogEntry, 256))
		app.coreStarter = func(*Profile, Settings) error { return nil }
		return app, store, saved
	}
	installEgressSeam := func(t *testing.T, seen *[]string, probeCalls *int) {
		t.Helper()
		withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
			*seen = append(*seen, p.Address)
			switch p.Address {
			case "203.0.113.55":
				p.CountryCode, p.CountryName = "IR", "Iran"
				return true, nil
			case "203.0.113.9", "198.51.100.77":
				p.CountryCode, p.CountryName = "US", "United States"
				return true, nil
			}
			return false, nil
		})
		withEgressProbeSeam(t, func(*App) *IPTestResult {
			*probeCalls++
			// API fields intentionally disagree: local GeoIP keyed by the
			// measured egress IP must win.
			return &IPTestResult{IP: "203.0.113.55", CC: "US", Country: "United States"}
		})
	}

	t.Run("aether", func(t *testing.T) {
		var seen []string
		probeCalls := 0
		installEgressSeam(t, &seen, &probeCalls)
		old := time.Now().Add(-time.Hour).UTC()
		app, store, saved := newConnectFixture(t, Profile{
			Name: "aether-egress", Core: CoreSingBox, Protocol: "aether",
			Address: "203.0.113.9", Port: 443,
			Aether: aetherSettings{Protocol: "masque", Transport: "h2"},
			// Stale endpoint-derived flag that the measurement must replace.
			CountryCode: "US", CountryName: "United States", CountryAt: &old,
		})
		if err := app.Connect(saved.ID); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if probeCalls != 1 {
			t.Fatalf("egress probe calls = %d, want 1", probeCalls)
		}
		if len(seen) != 1 || seen[0] != "203.0.113.55" {
			t.Fatalf("lookup hosts = %v, want only measured egress [203.0.113.55]", seen)
		}
		got, ok := store.GetProfile(saved.ID)
		if !ok {
			t.Fatal("profile vanished")
		}
		if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil {
			t.Fatalf("connected country = (%q, %q, %v), want IR/Iran with timestamp",
				got.CountryCode, got.CountryName, got.CountryAt)
		}
	})

	t.Run("sni spoofing", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			withElevated(t, true)
		}
		var seen []string
		probeCalls := 0
		installEgressSeam(t, &seen, &probeCalls)
		old := time.Now().Add(-time.Hour).UTC()
		app, store, saved := newConnectFixture(t, Profile{
			Name: "spoof-egress", Core: CoreSpoof, Protocol: "trojan",
			Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
			TLS: true, Network: "ws", ServerName: "www.node.example",
			Host:        "www.node.example",
			CountryCode: "US", CountryName: "United States", CountryAt: &old,
		})
		if err := store.UpdateSNI(func(st *Settings) {
			st.SNISelectedIP = "198.51.100.77"
			st.SNISelectedSNI = "example.com"
		}); err != nil {
			t.Fatal(err)
		}
		app.coreStarter = func(*Profile, Settings) error {
			app.spoofMgr.mu.Lock()
			app.spoofMgr.running = true
			app.spoofMgr.endpointIP = "198.51.100.77"
			app.spoofMgr.endpointSNI = "example.com"
			app.spoofMgr.mu.Unlock()
			return nil
		}
		t.Cleanup(func() {
			app.spoofMgr.mu.Lock()
			app.spoofMgr.running = false
			app.spoofMgr.endpointIP = ""
			app.spoofMgr.endpointSNI = ""
			app.spoofMgr.mu.Unlock()
		})
		if err := app.Connect(saved.ID); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if probeCalls != 1 {
			t.Fatalf("egress probe calls = %d, want 1", probeCalls)
		}
		if len(seen) != 1 || seen[0] != "203.0.113.55" {
			t.Fatalf("lookup hosts = %v, want only measured egress [203.0.113.55]", seen)
		}
		got, ok := store.GetProfile(saved.ID)
		if !ok {
			t.Fatal("profile vanished")
		}
		if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil {
			t.Fatalf("connected spoof country = (%q, %q, %v), want IR/Iran with timestamp",
				got.CountryCode, got.CountryName, got.CountryAt)
		}
	})
}

// TestConnectEgressStampWithAutoDetectOff: opaque profiles (Aether /
// SNI-spoofing) must still have their real egress measured on Connect even
// when GeoIPAutoDetect is off — the measured exit country is their only
// valid flag. Ordinary profiles keep respecting the auto-detect toggle.
func TestConnectEgressStampWithAutoDetectOff(t *testing.T) {
	newStore := func(t *testing.T) *ConfigStore {
		t.Helper()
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
		return store
	}
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("aether measured despite auto-detect off", func(t *testing.T) {
		probeCalls := 0
		withEgressProbeSeam(t, func(*App) *IPTestResult {
			probeCalls++
			return &IPTestResult{IP: "203.0.113.55", CC: "US", Country: "United States"}
		})
		lookupCalls := 0
		withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
			lookupCalls++
			if p.Address == "203.0.113.55" {
				p.CountryCode, p.CountryName = "IR", "Iran"
				return true, nil
			}
			return false, nil
		})
		store := newStore(t)
		saved, err := store.SaveProfile(Profile{
			Name: "aether-off", Core: CoreSingBox, Protocol: "aether",
			Address: "203.0.113.9", Port: 443,
			Aether:      aetherSettings{Protocol: "masque", Transport: "h2"},
			CountryCode: "US", CountryName: "United States", CountryAt: &old,
		})
		if err != nil {
			t.Fatal(err)
		}
		app := NewApp(store, make(chan LogEntry, 256))
		app.coreStarter = func(*Profile, Settings) error { return nil }
		if err := app.Connect(saved.ID); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if probeCalls != 1 {
			t.Fatalf("egress probe calls with auto-detect off = %d, want 1", probeCalls)
		}
		if lookupCalls != 1 {
			t.Fatalf("country lookup calls with auto-detect off = %d, want 1", lookupCalls)
		}
		got, ok := store.GetProfile(saved.ID)
		if !ok {
			t.Fatal("profile vanished")
		}
		if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil || got.CountryAt.Equal(old) {
			t.Fatalf("country with auto-detect off = (%q, %q, %v), want measured IR/Iran with a fresh timestamp",
				got.CountryCode, got.CountryName, got.CountryAt)
		}
	})

	t.Run("ordinary profile respects auto-detect off", func(t *testing.T) {
		probeCalls := 0
		withEgressProbeSeam(t, func(*App) *IPTestResult {
			probeCalls++
			return &IPTestResult{IP: "203.0.113.55", CC: "IR", Country: "Iran"}
		})
		lookupCalls := 0
		withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
			lookupCalls++
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		})
		store := newStore(t)
		saved, err := store.SaveProfile(Profile{
			Name: "ordinary-off", Core: CoreSingBox, Protocol: "vless",
			Address: "185.51.200.2", Port: 443,
			IDOrPassword: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
			CountryCode:  "US", CountryName: "United States", CountryAt: &old,
		})
		if err != nil {
			t.Fatal(err)
		}
		app := NewApp(store, make(chan LogEntry, 256))
		app.coreStarter = func(*Profile, Settings) error { return nil }
		if err := app.Connect(saved.ID); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if probeCalls != 0 {
			t.Fatalf("ordinary egress probe calls with auto-detect off = %d, want 0", probeCalls)
		}
		if lookupCalls != 0 {
			t.Fatalf("ordinary lookup calls with auto-detect off = %d, want 0", lookupCalls)
		}
		got, ok := store.GetProfile(saved.ID)
		if !ok {
			t.Fatal("profile vanished")
		}
		if got.CountryCode != "US" || got.CountryName != "United States" || got.CountryAt == nil || !got.CountryAt.Equal(old) {
			t.Fatalf("ordinary country with auto-detect off = (%q, %q, %v), want untouched US/United States/%v",
				got.CountryCode, got.CountryName, got.CountryAt, old)
		}
	})
}

// withFakeIPInfoAPI points probeEgressIP at a local HTTP proxy that answers
// the ip2location query with the given JSON body.
func withFakeIPInfoAPI(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	old := ipInfoAPI
	ipInfoAPI = srv.URL + "/"
	t.Cleanup(func() { ipInfoAPI = old })
	return strings.TrimPrefix(srv.URL, "http://")
}

// TestProbeEgressIPParsesCountryName: the egress probe parses the API's
// country_code and country_name (fallback name when no local DB exists),
// trimming whitespace and upper-casing the code.
func TestProbeEgressIPParsesCountryName(t *testing.T) {
	proxyAddr := withFakeIPInfoAPI(t, `{"ip":" 203.0.113.55 ","country_code":" ir ","country_name":" Iran "}`)
	r, err := probeEgressIP(context.Background(), proxyAddr)
	if err != nil {
		t.Fatalf("probeEgressIP: %v", err)
	}
	if r == nil || r.IP != "203.0.113.55" || r.CC != "IR" || r.Country != "Iran" {
		t.Fatalf("probeEgressIP = %+v, want IP 203.0.113.55 / IR / Iran", r)
	}
}

// TestProbeActiveEgressThroughLocalProxy: with a running core the default
// probe queries the active mixed inbound and returns the measured egress
// with the API's country; without a running core it is a nil no-op.
func TestProbeActiveEgressThroughLocalProxy(t *testing.T) {
	proxyAddr := withFakeIPInfoAPI(t, `{"ip":"203.0.113.55","country_code":"IR","country_name":"Iran"}`)
	u, err := url.Parse("http://" + proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse fake proxy port: %v", err)
	}
	a := newGeoTestApp(t)
	s := a.store.GetSettings()
	s.MixedPort = port
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	if r := a.probeActiveEgress(); r != nil {
		t.Fatalf("probeActiveEgress() = %+v with no running core, want nil", r)
	}
	a.cores.mu.Lock()
	a.cores.running = true
	a.cores.activeCore = CoreSingBox
	a.cores.mu.Unlock()
	t.Cleanup(func() {
		a.cores.mu.Lock()
		a.cores.running = false
		a.cores.mu.Unlock()
	})
	r := a.probeActiveEgress()
	if r == nil || r.IP != "203.0.113.55" || r.CC != "IR" || r.Country != "Iran" {
		t.Fatalf("probeActiveEgress() = %+v, want IP 203.0.113.55 / IR / Iran", r)
	}
}

// TestStampMeasuredCountryResolution pins the measured-country helper:
// local GeoIP keyed by the egress IP wins, API country fields are the
// fallback, malformed codes are rejected, and an identical stamp is not
// rewritten (timestamp preserved).
func TestStampMeasuredCountryResolution(t *testing.T) {
	t.Run("local GeoIP wins over API fields", func(t *testing.T) {
		withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
			if p.Address == "203.0.113.55" {
				p.CountryCode, p.CountryName = "DE", "Germany"
				return true, nil
			}
			return false, nil
		})
		a := newGeoTestApp(t)
		p, err := a.store.SaveProfile(Profile{ID: "m1", Name: "m1", Address: "8.8.8.8"})
		if err != nil {
			t.Fatal(err)
		}
		a.stampMeasuredCountry(p.ID, &IPTestResult{IP: "203.0.113.55", CC: "US", Country: "United States"}, true)
		got, _ := a.store.GetProfile(p.ID)
		if got.CountryCode != "DE" || got.CountryName != "Germany" || got.CountryAt == nil {
			t.Fatalf("measured country = (%q, %q, %v), want DE/Germany with timestamp",
				got.CountryCode, got.CountryName, got.CountryAt)
		}
	})

	t.Run("API country_name fallback", func(t *testing.T) {
		withCountryLookupSeam(t, func(*App, *Profile) (bool, error) { return false, nil })
		a := newGeoTestApp(t)
		p, err := a.store.SaveProfile(Profile{ID: "m2", Name: "m2", Address: "8.8.8.8"})
		if err != nil {
			t.Fatal(err)
		}
		a.stampMeasuredCountry(p.ID, &IPTestResult{IP: "203.0.113.56", CC: "ir", Country: "Iran"}, true)
		got, _ := a.store.GetProfile(p.ID)
		if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil {
			t.Fatalf("fallback country = (%q, %q, %v), want IR/Iran with timestamp",
				got.CountryCode, got.CountryName, got.CountryAt)
		}
	})

	t.Run("malformed code without name ignored", func(t *testing.T) {
		withCountryLookupSeam(t, func(*App, *Profile) (bool, error) { return false, nil })
		a := newGeoTestApp(t)
		p, err := a.store.SaveProfile(Profile{ID: "m3", Name: "m3", Address: "8.8.8.8"})
		if err != nil {
			t.Fatal(err)
		}
		a.stampMeasuredCountry(p.ID, &IPTestResult{IP: "203.0.113.57", CC: "CLOUDFLARE"}, true)
		got, _ := a.store.GetProfile(p.ID)
		assertNoCountry(t, "malformed-code profile", got)
	})

	t.Run("same code and name keeps timestamp", func(t *testing.T) {
		withCountryLookupSeam(t, func(*App, *Profile) (bool, error) { return false, nil })
		a := newGeoTestApp(t)
		p, err := a.store.SaveProfile(Profile{ID: "m4", Name: "m4", Address: "8.8.8.8"})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
		if !a.store.UpdateProfileCountry(p.ID, "IR", "Iran", &at) {
			t.Fatal("seed country failed")
		}
		a.stampMeasuredCountry(p.ID, &IPTestResult{IP: "203.0.113.58", CC: "IR", Country: "Iran"}, true)
		got, _ := a.store.GetProfile(p.ID)
		if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil || !got.CountryAt.Equal(at) {
			t.Fatalf("redundant stamp rewrote country = (%q, %q, %v), want IR/Iran/%v",
				got.CountryCode, got.CountryName, got.CountryAt, at)
		}
	})
}

// TestStartIPTestStampsActiveProfileWithAutoDetectOff: a manual IP test is
// an explicit egress measurement, so it stamps the active profile even
// when GeoIPAutoDetect is off.
func TestStartIPTestStampsActiveProfileWithAutoDetectOff(t *testing.T) {
	var lookupHosts []string
	withCountryLookupSeam(t, func(a *App, p *Profile) (bool, error) {
		lookupHosts = append(lookupHosts, p.Address)
		return false, nil // force the API fallback
	})
	withIPTestProbeSeam(t, func(*App, *Profile, Settings) (*IPTestResult, error) {
		return &IPTestResult{OutboundTag: "proxy", IP: "203.0.113.60", CC: "IR", Country: "Iran"}, nil
	})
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
		ID: "active-ip", Name: "active", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 64))
	app.cores.mu.Lock()
	app.cores.running = true
	app.cores.activeCore = CoreSingBox
	app.cores.activeID = saved.ID
	app.cores.mu.Unlock()
	r, err := app.StartIPTest()
	if err != nil {
		t.Fatalf("StartIPTest: %v", err)
	}
	if r == nil || r.IP != "203.0.113.60" || r.CC != "IR" || r.Country != "Iran" {
		t.Fatalf("StartIPTest result = %+v, want measured IP/IR/Iran", r)
	}
	if len(lookupHosts) != 1 || lookupHosts[0] != "203.0.113.60" {
		t.Fatalf("measured lookup hosts = %v, want [203.0.113.60]", lookupHosts)
	}
	got, ok := store.GetProfile(saved.ID)
	if !ok {
		t.Fatal("active profile vanished")
	}
	if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil {
		t.Fatalf("active profile country = (%q, %q, %v), want IR/Iran with timestamp",
			got.CountryCode, got.CountryName, got.CountryAt)
	}
}

// TestLoadClearsEndpointCountryFlagsForOpaqueProfiles: old state documents
// carry endpoint-derived flags (typically US) on Aether / SNI-spoofing
// profiles. Loading them once clears those wrong flags, keeps ordinary
// profile flags, and persists the marker so freshly measured flags are not
// cleared on the next launch.
func TestLoadClearsEndpointCountryFlagsForOpaqueProfiles(t *testing.T) {
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Profile{
		{ID: "aeth", Name: "aeth", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177, Aether: aetherSettings{Protocol: "wg"}},
		{ID: "spoof", Name: "spoof", Core: CoreSpoof, Protocol: "trojan",
			Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
			TLS: true, Network: "ws", ServerName: "www.node.example"},
		{ID: "plain", Name: "plain", Core: CoreSingBox, Protocol: "vless",
			Address: "185.51.200.2", Port: 443},
	} {
		if _, err := store.SaveProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	oldState := `{"version":1,"profiles":{` +
		`"aeth":{"countryCode":"US","countryName":"United States","countryAt":"2026-01-01T00:00:00Z"},` +
		`"spoof":{"countryCode":"US","countryName":"United States","countryAt":"2026-01-01T00:00:00Z"},` +
		`"plain":{"countryCode":"US","countryName":"United States","countryAt":"2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(oldState), 0o644); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aeth", "spoof"} {
		p, ok := reopened.GetProfile(id)
		if !ok {
			t.Fatalf("profile %s vanished", id)
		}
		assertNoCountry(t, "migrated "+id, p)
	}
	plain, ok := reopened.GetProfile("plain")
	if !ok || plain.CountryCode != "US" || plain.CountryName != "United States" || plain.CountryAt == nil {
		t.Fatalf("ordinary profile after migration = %+v (ok=%v), want US preserved", plain, ok)
	}
	state, exists, err := readConfigState(filepath.Join(dir, "state.json"))
	if err != nil || !exists {
		t.Fatalf("readConfigState = exists=%v err=%v", exists, err)
	}
	if state.CountryModel != countryModelEgress {
		t.Fatalf("state.CountryModel = %d, want %d (migration marker must persist)", state.CountryModel, countryModelEgress)
	}
	if r, ok := state.Profiles["aeth"]; ok && (r.CountryCode != "" || r.CountryName != "" || r.CountryAt != nil) {
		t.Fatalf("migrated state kept Aether country: %+v", r)
	}
	if state.Profiles["plain"].CountryCode != "US" {
		t.Fatalf("migrated state lost ordinary country: %+v", state.Profiles["plain"])
	}

	// A freshly measured flag must survive the next load once the marker
	// is persisted.
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	if !reopened.UpdateProfileCountry("aeth", "IR", "Iran", &at) {
		t.Fatal("UpdateProfileCountry(aeth) failed")
	}
	if err := reopened.Flush(); err != nil {
		t.Fatal(err)
	}
	again, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := again.GetProfile("aeth")
	if !ok || got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil {
		t.Fatalf("measured flag after reopen = %+v (ok=%v), want IR/Iran preserved", got, ok)
	}

	t.Run("legacy config embedded flags", func(t *testing.T) {
		dir := t.TempDir()
		cfg := fileConfig{Profiles: []Profile{{
			ID: "legacy-aeth", Name: "legacy", Core: CoreSingBox, Protocol: "aether",
			Address: "162.159.192.67", Port: 4177,
			Aether:      aetherSettings{Protocol: "wg"},
			CountryCode: "US", CountryName: "United States",
		}}}
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := NewConfigStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		p, ok := store.GetProfile("legacy-aeth")
		if !ok {
			t.Fatal("legacy profile vanished")
		}
		assertNoCountry(t, "legacy Aether after migration", p)
		state, exists, err := readConfigState(filepath.Join(dir, "state.json"))
		if err != nil || !exists {
			t.Fatalf("legacy migration state = exists=%v err=%v", exists, err)
		}
		if state.CountryModel != countryModelEgress {
			t.Fatalf("legacy migrated CountryModel = %d, want %d", state.CountryModel, countryModelEgress)
		}
	})
}

// TestAetherEndpointHostTracksResolvedRun: the manager records the outer
// endpoint the fake engine reports (or the argv pins when it is quiet),
// ignores lookups for another profile, and clears it on stop/replacement.
// This stays useful for diagnostics/logging even though the endpoint is no
// longer used to stamp the country flag.
func TestAetherEndpointHostTracksResolvedRun(t *testing.T) {
	installFakeAether(t)
	prev := aetherReadyPoll
	aetherReadyPoll = 10 * time.Millisecond
	t.Cleanup(func() { aetherReadyPoll = prev })
	s := DefaultSettings()
	s.SystemProxy = false

	t.Run("reported endpoint, profile scoped and cleared on stop", func(t *testing.T) {
		t.Setenv(fakeAetherModeEnv, fakeAetherModeConnectInfo)
		m := NewAetherManager(make(chan LogEntry, 256))
		p := fakeAetherProfile()
		port, token, err := m.StartWithToken(p, s)
		if err != nil {
			t.Fatalf("StartWithToken: %v", err)
		}
		if port <= 0 {
			t.Fatalf("port = %d, want > 0", port)
		}
		if got := m.EndpointHost(p.ID); got != "162.159.192.10" {
			t.Fatalf("EndpointHost(%q) = %q, want 162.159.192.10", p.ID, got)
		}
		if got := m.EndpointHost("someone-else"); got != "" {
			t.Fatalf("EndpointHost(other) = %q, want empty", got)
		}
		if err := m.StopToken(token); err != nil {
			t.Fatalf("StopToken: %v", err)
		}
		if got := m.EndpointHost(p.ID); got != "" {
			t.Fatalf("EndpointHost after stop = %q, want empty", got)
		}
	})

	t.Run("fallback pinned endpoint and replacement", func(t *testing.T) {
		t.Setenv(fakeAetherModeEnv, fakeAetherModeConnectInfo)
		m := NewAetherManager(make(chan LogEntry, 256))
		first := fakeAetherProfile()
		_, token1, err := m.StartWithToken(first, s)
		if err != nil {
			t.Fatalf("StartWithToken(first): %v", err)
		}
		defer func() { _ = m.StopToken(token1) }()
		if got := m.EndpointHost(first.ID); got != "162.159.192.10" {
			t.Fatalf("first EndpointHost = %q, want 162.159.192.10", got)
		}

		// Quiet fake engine: the endpoint comes from the pinned --peer in
		// the argv; replacing the run drops the old profile's endpoint.
		t.Setenv(fakeAetherModeEnv, "")
		second := fakeAetherProfile()
		second.ID = "a2"
		second.Address = "203.0.113.10"
		_, token2, err := m.StartWithToken(second, s)
		if err != nil {
			t.Fatalf("StartWithToken(second): %v", err)
		}
		defer func() { _ = m.StopToken(token2) }()
		if got := m.EndpointHost(first.ID); got != "" {
			t.Fatalf("old profile endpoint after replacement = %q, want empty", got)
		}
		if got := m.EndpointHost(second.ID); got != "203.0.113.10" {
			t.Fatalf("fallback EndpointHost = %q, want 203.0.113.10", got)
		}
	})
}

// TestShippedGeoDBStampsFlagsForCDNProfileKinds: ordinary CDN-fronted
// profiles (Decoy222, IPv6 oob, F&F) still resolve an immediate endpoint
// flag with the genuine GeoLite2-Country asset and registered_country
// fallback. Aether and SNI-spoofing profiles dial the same Cloudflare
// ranges but must stay unflagged at save time because their real exit
// differs from the front's GeoIP country and is only known after a
// measured connect or IP test.
func TestShippedGeoDBStampsFlagsForCDNProfileKinds(t *testing.T) {
	skipUnlessStockGeoDB(t, "assets/GeoLite2-Country.mmdb")

	fm := `{"tcp": [{"type": "merge", "settings": {"times": 100, "delayMs": 30, "maxBytes": 16384}}, {"type": "fragment", "settings": {"packets": "1-1", "lengths": ["43"], "delays": ["30"], "maxSplit": "2"}}]}`
	decoyLink := "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@104.16.124.96:443" +
		"?type=ws&security=tls&sni=abibas.nl.eu.org&host=abibas.nl.eu.org" +
		"&path=%2Fl33tLhx0SFASG4l9FERJ1g&fp=chrome" +
		"&dialMode=Decoy222.auto.chatgpt.com#Decoy222"
	oobLink := "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@[2606:4700:4408::ac40:9bd1]:443" +
		"?type=ws&security=tls&sni=usa.fortunate.de5.net&host=usa.fortunate.de5.net" +
		"&path=%2Fws&fp=chrome&alpn=h2" +
		"&dialMode=oob.0,0&fm=" + url.QueryEscape(fm) + "#IPv6%20oob"
	ffMask := `{"tcp":[{"type":"fragment","settings":{"packets":"tlshello","lengths":["0","104","1"],"delays":["0"],"maxSplit":"0"}},{"type":"fragment","settings":{"packets":"1-1","lengths":["114","1"],"delays":["1"],"maxSplit":"11"}}]}`
	ffLink := "vless://a5b1d16b-719b-4bd6-9d7b-fe6d84607da9@188.114.98.0:443" +
		"?encryption=none&security=tls&type=xhttp&host=fortuna.masynbazar.ru&path=%2F" +
		"&mode=packet-up&sni=fortuna.masynbazar.ru&alpn=h2&fp=unsafe" +
		"&fm=" + url.QueryEscape(ffMask) + "#F%26F"

	for _, tc := range []struct {
		name string
		link string
	}{
		{"decoy222", decoyLink},
		{"ipv6 oob", oobLink},
		{"F&F", ffLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newGeoTestApp(t)
			p, err := parseOneLink(tc.link)
			if err != nil {
				t.Fatalf("parseOneLink: %v", err)
			}
			saved, err := a.SaveProfile(*p)
			if err != nil {
				t.Fatalf("SaveProfile: %v", err)
			}
			if saved.CountryCode != "US" || saved.CountryName != "United States" || saved.CountryAt == nil {
				t.Fatalf("country = (%q, %q, %v), want US/United States with timestamp",
					saved.CountryCode, saved.CountryName, saved.CountryAt)
			}
		})
	}

	t.Run("aether two-hop", func(t *testing.T) {
		a := newGeoTestApp(t)
		saved, err := a.SaveProfile(Profile{
			Name: "aether-gool", Core: CoreSingBox, Protocol: "aether",
			Aether: aetherSettings{
				Protocol: "gool",
				WiwOuter: "162.159.192.4:443",
				WiwInner: "162.159.192.5:443",
			},
		})
		if err != nil {
			t.Fatalf("SaveProfile: %v", err)
		}
		assertNoCountry(t, "shipped-DB Aether save", saved)
	})

	t.Run("sni spoofing", func(t *testing.T) {
		a := newGeoTestApp(t)
		setSNISelectionForTest(t, a.store, "104.16.124.96", "example.com")
		saved, err := a.SaveProfile(Profile{
			Name: "spoof", Core: CoreSpoof, Protocol: "trojan",
			Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
			TLS: true, Network: "ws", ServerName: "www.node.example",
			Host: "www.node.example",
		})
		if err != nil {
			t.Fatalf("SaveProfile: %v", err)
		}
		assertNoCountry(t, "shipped-DB spoof save", saved)
	})
}

// TestActiveProfileToolProbeReloadsProfiles: running an IP/speed test on
// the already-connected active profile takes the fast path in
// withSwitchedProfile; that branch must still reload profiles so a newly
// measured country flag appears immediately.
func TestActiveProfileToolProbeReloadsProfiles(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("components", "adv", "ProfileToolsPanel.vue"))
	fn := regexp.MustCompile(`(?s)async function withSwitchedProfile\(.*?\n\}`).FindString(src)
	if fn == "" {
		t.Fatal("ProfileToolsPanel.vue defines no withSwitchedProfile()")
	}
	branchAt := strings.Index(fn, "if (wasRunning && wasProfile === id)")
	if branchAt < 0 {
		t.Fatal("withSwitchedProfile() has no already-connected fast path")
	}
	branch := fn[branchAt:]
	if next := strings.Index(branch, "await settings.setActiveProfileId(id)"); next >= 0 {
		branch = branch[:next]
	}
	if !strings.Contains(branch, "profiles.load()") {
		t.Error("withSwitchedProfile() active-profile fast path does not reload profiles after an IP test")
	}
}

// TestConnectReloadsProfilesForFreshFlags: the backend stamps the country
// during Connect, so the store's finally must reload the profile list
// alongside settings or the newly detected flag would not appear until a
// manual refresh.
func TestConnectReloadsProfilesForFreshFlags(t *testing.T) {
	store := readFrontendSrc(t, filepath.Join("stores", "connection.ts"))
	run := regexp.MustCompile(`(?s)async function runConnect\(.*?\n  \}`).FindString(store)
	if run == "" {
		t.Fatal("connection.ts defines no runConnect()")
	}
	finallyAt := strings.Index(run, "} finally {")
	if finallyAt < 0 {
		t.Fatal("runConnect() has no finally block")
	}
	finally := run[finallyAt:]
	if !strings.Contains(finally, "useProfilesStore().load()") {
		t.Error("runConnect() finally does not reload profiles after Connect")
	}
	if !strings.Contains(finally, "settings.load()") {
		t.Error("runConnect() finally dropped its settings reload")
	}
}
