package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestConfigPersistsSNIAutoScanSetting: the connect-time scanner is
// opt-in (default off) and the choice survives a config reload.
func TestConfigPersistsSNIAutoScanSetting(t *testing.T) {
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	def := store.GetSettings()
	if def.SNIAutoScanOnConnect || def.SNIAutoScanOnStartup || def.SNIAutoScanOnNetworkChange || def.SNIAutoScanDaily {
		t.Fatal("SNI auto-scan and its scheduler toggles must default to off")
	}
	s := store.GetSettings()
	s.SNIAutoScanOnConnect = true
	s.SNIAutoScanOnStartup = true
	s.SNIAutoScanOnNetworkChange = true
	s.SNIAutoScanDaily = true
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	// History is backend-owned: a stale frontend snapshot posting its old
	// (empty) list must not erase a run recorded after it was loaded.
	if err := store.UpdateSNIAutoScanHistory(func([]SNIAutoScanHistoryEntry) []SNIAutoScanHistoryEntry {
		return []SNIAutoScanHistoryEntry{{At: "2026-01-01T00:00:00Z", Trigger: "startup", IP: "192.0.2.1", SNI: "example.com", OK: true}}
	}); err != nil {
		t.Fatal(err)
	}
	stale := store.GetSettings()
	stale.SNIAutoScanHistory = nil
	stale.Theme = "light"
	if err := store.SaveSettings(stale); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.GetSettings()
	if !got.SNIAutoScanOnConnect || !got.SNIAutoScanOnStartup || !got.SNIAutoScanOnNetworkChange || !got.SNIAutoScanDaily {
		t.Fatalf("SNI auto-scan settings were not persisted: %+v", got)
	}
	if len(got.SNIAutoScanHistory) != 1 || got.SNIAutoScanHistory[0].Trigger != "startup" {
		t.Fatalf("SNI auto-scan history was not persisted or was clobbered: %+v", got.SNIAutoScanHistory)
	}
}

func TestSNIAutoScanHistoryCappedNewestFirst(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 16))
	for i := 0; i < maxSNIAutoScanHistory+5; i++ {
		app.recordSNIAutoScanHistory(fmt.Sprintf("run-%d", i), autoScanPairResult{}, false, 1, 0, "no passing pair")
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != maxSNIAutoScanHistory {
		t.Fatalf("history len = %d, want cap %d", len(hist), maxSNIAutoScanHistory)
	}
	if hist[0].Trigger != fmt.Sprintf("run-%d", maxSNIAutoScanHistory+4) || hist[len(hist)-1].Trigger != "run-5" {
		t.Fatalf("history order = first %q last %q, want newest-first capped", hist[0].Trigger, hist[len(hist)-1].Trigger)
	}
	// The returned list is detached from the store's live slice.
	hist[0].Trigger = "mutated"
	again := store.GetSettings().SNIAutoScanHistory
	if again[0].Trigger == "mutated" {
		t.Fatal("SNIAutoScanHistory aliased the store's live history slice")
	}
}

func TestSNIAutoScanFrontendWiring(t *testing.T) {
	backend := readLocalSrc(t, "types.go")
	for _, want := range []string{
		`SNIAutoScanOnConnect bool`, `json:"sniAutoScanOnConnect,omitempty"`,
		`SNIAutoScanOnStartup       bool`, `json:"sniAutoScanOnStartup,omitempty"`,
		`SNIAutoScanOnNetworkChange bool`, `json:"sniAutoScanOnNetworkChange,omitempty"`,
		`SNIAutoScanDaily           bool`, `json:"sniAutoScanDaily,omitempty"`,
		`SNIAutoScanHistory []SNIAutoScanHistoryEntry`, `json:"sniAutoScanHistory,omitempty"`,
	} {
		if !strings.Contains(backend, want) {
			t.Errorf("backend Settings missing SNI auto-scan/scheduler field %q", want)
		}
	}
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	for _, want := range []string{
		"sniAutoScanOnConnect?: boolean", "sniAutoScanOnConnect: false",
		"sniAutoScanOnStartup?: boolean", "sniAutoScanOnStartup: false",
		"sniAutoScanOnNetworkChange?: boolean", "sniAutoScanOnNetworkChange: false",
		"sniAutoScanDaily?: boolean", "sniAutoScanDaily: false",
		"sniAutoScanHistory?: SNIAutoScanHistoryEntry[]", "interface SNIAutoScanHistoryEntry",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("frontend Settings/types missing %q", want)
		}
	}
	panel := readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue"))
	for _, want := range []string{
		"sniAutoScanOnConnect", "autoScanOn", "saveAutoScan", "settings.save()",
		"bumpSniSelectionRev", "sniSelectionRev",
		"setScheduler", "sniAutoScanOnStartup", "sniAutoScanOnNetworkChange", "sniAutoScanDaily",
		"sniAutoScanHistory", "sniHistory", "schedSaving", "scanSNIStatus", "scanInfo", "scanActive",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("SNI panel missing auto-scan/scheduler wiring %q", want)
		}
	}
	api := readFrontendSrc(t, "api.ts")
	if !strings.Contains(api, "sniAutoScanHistory") || !strings.Contains(api, "App.SNIAutoScanHistory") {
		t.Error("api.ts missing SNIAutoScanHistory wrapper")
	}
	bindings := readLocalSrc(t, filepath.Join("frontend", "bindings", "nekogo", "app.ts"))
	if !strings.Contains(bindings, "SNIAutoScanHistory") {
		t.Error("generated Wails bindings missing SNIAutoScanHistory")
	}
	if !strings.Contains(types, "sniSelectionRev?: number") {
		t.Error("frontend Settings does not mirror sniSelectionRev")
	}
	conn := readFrontendSrc(t, filepath.Join("stores", "connection.ts"))
	if !strings.Contains(conn, "await settings.load()") {
		t.Error("connection store does not reload settings after Connect (stale pins after auto-scan)")
	}
	settingsPanel := readFrontendSrc(t, filepath.Join("components", "SettingsPanel.vue"))
	if !strings.Contains(settingsPanel, `field: 'sniAutoScanOnConnect'`) {
		t.Error("Settings -> Connection has no SNI auto-scan toggle row")
	}
}

func TestSNIAutoScanCandidatesUseCheckedEntries(t *testing.T) {
	no := false
	s := DefaultSettings()
	s.SNIIPs = []SNIIP{
		{IP: "203.0.113.9", Selected: &no},
		{IP: " 127.0.0.1 ", Source: "a"},
		{IP: "127.0.0.1", Source: "dup"},
		{IP: "127.0.0.2", Source: "b"},
	}
	s.SNISNIs = []SNISNI{
		{Host: "dead.example.com", Selected: &no},
		{Host: "Example.COM.", Source: "a"},
		{Host: "example.com", Source: "dup"},
		{Host: "other.example.com", Source: "b"},
	}
	ips, snis, err := autoScanSNICandidates(&Profile{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(ips, ","), "127.0.0.1,127.0.0.2"; got != want {
		t.Fatalf("ips = %q, want %q", got, want)
	}
	if got, want := strings.Join(snis, ","), "example.com,other.example.com"; got != want {
		t.Fatalf("snis = %q, want %q", got, want)
	}
}

func TestSNIAutoScanCandidatesFallBackToOneResolvedTarget(t *testing.T) {
	s := DefaultSettings()
	// Checked IPs exist, no checked SNI: resolveSNITarget supplies the
	// pinned decoy SNI (loose pin, no DNS needed for this dimension).
	s.SNIIPs = []SNIIP{{IP: "192.0.2.10"}}
	s.SNISNIs = nil
	s.SNISelectedIP = "198.51.100.7"
	s.SNISelectedSNI = "Fallback.Example.COM."
	p := Profile{Name: "loop", Address: "127.0.0.1", Port: 40443, ServerName: "example.com"}
	ips, snis, err := autoScanSNICandidates(&p, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 1 || ips[0] != "192.0.2.10" || len(snis) != 1 || snis[0] != "fallback.example.com" {
		t.Fatalf("fallback candidates = ips %v snis %v, want checked IPs x fallback.example.com", ips, snis)
	}
	// No checked entries at all: both dimensions fall back to the loose
	// pins via resolveSNITarget (no list entries are invented).
	s.SNIIPs = nil
	s.SNISNIs = nil
	ips, snis, err = autoScanSNICandidates(&p, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 1 || ips[0] != "198.51.100.7" || len(snis) != 1 || snis[0] != "fallback.example.com" {
		t.Fatalf("loose-pin fallback = ips %v snis %v", ips, snis)
	}
}

func TestSNIAutoScanCandidateCaps(t *testing.T) {
	s := DefaultSettings()
	for i := 0; i < sniAutoScanMaxIPs+10; i++ {
		s.SNIIPs = append(s.SNIIPs, SNIIP{IP: fmt.Sprintf("10.0.0.%d", i+1)})
	}
	for i := 0; i < sniAutoScanMaxSNIs+10; i++ {
		s.SNISNIs = append(s.SNISNIs, SNISNI{Host: fmt.Sprintf("h%d.example.com", i)})
	}
	ips, snis, err := autoScanSNICandidates(&Profile{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != sniAutoScanMaxIPs || len(snis) != sniAutoScanMaxSNIs {
		t.Fatalf("candidate caps = %d IPs / %d SNIs, want %d/%d", len(ips), len(snis), sniAutoScanMaxIPs, sniAutoScanMaxSNIs)
	}
}

func TestPickBestAutoScanPair(t *testing.T) {
	results := []autoScanPairResult{
		{Result: SNIPairResult{IP: "a", SNI: "x", OK: false, LatencyMs: 1}, ipOrder: 0, sniOrder: 0},
		{Result: SNIPairResult{IP: "b", SNI: "x", OK: true, LatencyMs: 0}, ipOrder: 1, sniOrder: 0},
		{Result: SNIPairResult{IP: "c", SNI: "y", OK: true, LatencyMs: 40}, ipOrder: 2, sniOrder: 1},
		{Result: SNIPairResult{IP: "d", SNI: "y", OK: true, LatencyMs: 20}, ipOrder: 3, sniOrder: 1},
		{Result: SNIPairResult{IP: "e", SNI: "z", OK: true, LatencyMs: 20}, ipOrder: 3, sniOrder: 2},
		{Result: SNIPairResult{IP: "f", SNI: "z", OK: true, LatencyMs: 20}, ipOrder: 2, sniOrder: 2},
	}
	best, ok := pickBestAutoScanPair(results)
	if !ok {
		t.Fatal("no passing pair picked")
	}
	if best.Result.IP != "f" || best.Result.SNI != "z" || best.Result.LatencyMs != 20 {
		t.Fatalf("best = %+v, want f/z at 20ms (tie on 20ms resolved by lower ipOrder/sniOrder)", best)
	}
	if _, ok := pickBestAutoScanPair(results[:1]); ok {
		t.Fatal("failed-only results reported a passing pair")
	}
}

func withSNIScanPort(t *testing.T, port int) {
	t.Helper()
	old := sniScanPortOverride
	sniScanPortOverride = port
	t.Cleanup(func() { sniScanPortOverride = old })
}

func TestSNIAutoScanCandidatesOrderHealthyFirst(t *testing.T) {
	got := autoScanCheckedIPs([]SNIIP{
		{IP: "192.0.2.1", LastAt: "2026-01-01T00:00:00Z"},
		{IP: "192.0.2.2", LastOK: true, LastMs: 80, LastAt: "2026-01-01T00:00:00Z"},
		{IP: "192.0.2.3"},
		{IP: "192.0.2.4", LastOK: true, LastMs: 20, LastAt: "2026-01-01T00:00:00Z"},
	})
	if want := "192.0.2.4,192.0.2.2,192.0.2.3,192.0.2.1"; strings.Join(got, ",") != want {
		t.Fatalf("IP candidate order = %v, want %s (healthy first, failed last)", got, want)
	}
	snis := autoScanCheckedSNIs([]SNISNI{
		{Host: "dead.example.com", LastAt: "2026-01-01T00:00:00Z"},
		{Host: "slow.example.com", LastOK: true, LastMs: 90, LastAt: "2026-01-01T00:00:00Z"},
		{Host: "fresh.example.com"},
		{Host: "fast.example.com", LastOK: true, LastMs: 15, LastAt: "2026-01-01T00:00:00Z"},
	})
	if want := "fast.example.com,slow.example.com,fresh.example.com,dead.example.com"; strings.Join(snis, ",") != want {
		t.Fatalf("SNI candidate order = %v, want %s (healthy first, failed last)", snis, want)
	}
}

// Stage 2 (and the failed-ping fallback) must skip the pair whose ping
// just failed so the scan looks for a different SNI/IP combination and
// does not spend a probe re-testing it.
func TestRunSNIAutoScanProbesSkipsFailedPair(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	store, _ := newAutoScanStore(t, DefaultSettings())
	app := NewApp(store, make(chan LogEntry, 64))
	results, err := app.runSNIAutoScanProbesSkip(t.Context(), []string{"127.0.0.1"}, []string{"wrong.example.org", "example.com"}, "127.0.0.1", "wrong.example.org")
	if err != nil {
		t.Fatalf("runSNIAutoScanProbesSkip: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("probed %d pair(s), want only the 1 non-skipped pair", len(results))
	}
	if results[0].Result.SNI != "example.com" || !results[0].Result.OK {
		t.Fatalf("result = %+v, want the passing example.com pair", results[0].Result)
	}
}

func newAutoScanStore(t *testing.T, s Settings) (*ConfigStore, Profile) {
	t.Helper()
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	prof := Profile{
		Name: "spoof test", Core: CoreSpoof, Protocol: "trojan",
		Address: "127.0.0.1", Port: 40443, IDOrPassword: "pw",
		TLS: true, Network: "ws",
	}
	saved, err := store.SaveProfile(prof)
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	return store, saved
}

func TestConnectAutoScanEnabledSelectsBestAndRefreshesSnapshot(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	no := false
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{
		{IP: "203.0.113.9", Source: "unchecked-ip", Selected: &no},
		{IP: "127.0.0.1", Source: "good-ip"},
	}
	s.SNISNIs = []SNISNI{
		{Host: "example.com", Source: "good-sni"},
		{Host: "wrong.example.org", Source: "bad-sni"},
		{Host: "dead.example.com", Source: "unchecked-sni", Selected: &no},
	}
	// The pinned pair is checked but its TLS handshake fails (certificate
	// name mismatch against the local test server), so the connect-time
	// check must fall through to scanning the checked candidates and pin
	// the passing example.com pair instead.
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "wrong.example.org"

	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var startedSettings Settings
	started := false
	app.coreStarter = func(p *Profile, got Settings) error {
		started = true
		startedSettings = got
		// Mimic SpoofManager.Start publishing the resolved target the
		// core was started with.
		app.spoofMgr.mu.Lock()
		app.spoofMgr.running = true
		app.spoofMgr.endpointIP = got.SNISelectedIP
		app.spoofMgr.endpointSNI = got.SNISelectedSNI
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
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called after auto-scan")
	}
	if startedSettings.SNISelectedIP != "127.0.0.1" || startedSettings.SNISelectedSNI != "example.com" {
		t.Fatalf("connect started with pins %q / %q, want scan-selected 127.0.0.1 / example.com",
			startedSettings.SNISelectedIP, startedSettings.SNISelectedSNI)
	}

	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("persisted pins = %q / %q, want 127.0.0.1 / example.com", got.SNISelectedIP, got.SNISelectedSNI)
	}
	if len(got.SNIIPs) != 2 || len(got.SNISNIs) != 3 {
		t.Fatalf("auto-scan changed list sizes: %d IPs / %d SNIs", len(got.SNIIPs), len(got.SNISNIs))
	}
	if got.SNIIPs[0].IP != "203.0.113.9" || got.SNIIPs[0].Source != "unchecked-ip" || got.SNIIPs[0].IsSelected() {
		t.Fatalf("unchecked IP row was rewritten: %+v", got.SNIIPs[0])
	}
	if got.SNIIPs[0].LastAt != "" || got.SNISNIs[2].LastAt != "" {
		t.Fatalf("unchecked rows were probed/stamped: ip=%+v sni=%+v", got.SNIIPs[0], got.SNISNIs[2])
	}
	if !got.SNIIPs[1].LastOK || got.SNIIPs[1].LastMs <= 0 || got.SNIIPs[1].LastAt == "" {
		t.Fatalf("passing IP not stamped: %+v", got.SNIIPs[1])
	}
	if !got.SNISNIs[0].LastOK || got.SNISNIs[0].LastAt == "" {
		t.Fatalf("passing SNI not stamped: %+v", got.SNISNIs[0])
	}
	if got.SNISNIs[1].LastOK || got.SNISNIs[1].LastAt == "" {
		t.Fatalf("failing SNI not stamped as failed: %+v", got.SNISNIs[1])
	}
	status, err := app.ScanSNIStatus()
	if err != nil {
		t.Fatalf("ScanSNIStatus: %v", err)
	}
	if status.Running {
		t.Fatal("shared scanner state still running after auto-scan")
	}
	found := false
	spoofSource := false
	connectedFound := false
	connectedInfo := false
	app.logMu.RLock()
	for _, e := range app.logBuf {
		if strings.Contains(e.Message, "SNI auto-scan selected 127.0.0.1 / example.com") {
			found = true
			spoofSource = e.Source == "spoof"
		}
		if e.Message == "SNI spoofing connected with sni: example.com ip: 127.0.0.1" {
			connectedFound = true
			connectedInfo = e.Source == "spoof" && e.Level == "info"
		}
	}
	app.logMu.RUnlock()
	if !found {
		t.Fatal("connect log has no auto-scan selection line")
	}
	if !spoofSource {
		t.Fatal("auto-scan selection log is not on the spoof source the SNI tab Logs shows")
	}
	if !connectedFound {
		t.Fatal("connect log has no colored SNI spoofing connected line with the selected sni/ip")
	}
	if !connectedInfo {
		t.Fatal("SNI spoofing connected line is not an info log on the spoof source")
	}
}

// TestConnectAutoScanHealthyCurrentPairSkipsFullScan: when the pinned pair
// and every other checked entry pass the connect-time ping, the auto
// scanner leaves the selection and the unchecked rest of the pool
// untouched (no costly full scan).
func TestConnectAutoScanHealthyCurrentPairSkipsFullScan(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	no := false
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1", Source: "good-ip"}}
	s.SNISNIs = []SNISNI{
		{Host: "example.com", Source: "pinned-sni"},
		{Host: "dead.example.com", Source: "unchecked-extra", Selected: &no},
	}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "example.com"

	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, g Settings) error { started = true; got = g; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called")
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("healthy ping changed pins to %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if !stored.SNIIPs[0].LastOK || stored.SNIIPs[0].LastAt == "" {
		t.Fatalf("current IP pair was not stamped OK: %+v", stored.SNIIPs[0])
	}
	if !stored.SNISNIs[0].LastOK || stored.SNISNIs[0].LastAt == "" {
		t.Fatalf("current SNI pair was not stamped OK: %+v", stored.SNISNIs[0])
	}
	if stored.SNISNIs[1].LastAt != "" || stored.SNISNIs[1].LastOK {
		t.Fatalf("full scan ran despite the healthy current pair: %+v", stored.SNISNIs[1])
	}
	found := false
	app.logMu.RLock()
	for _, e := range app.logBuf {
		if strings.Contains(e.Message, "skipping full scan") {
			found = true
		}
	}
	app.logMu.RUnlock()
	if !found {
		t.Fatal("connect log has no healthy-pair skip line")
	}
}

// With both dimensions configured, the connect-time auto scan pings
// every checked IP and checked SNI (against the selected/fallback
// counterpart) and, because some checked entries fail, scans the remaining
// checked IP x SNI matrix and keeps the fastest passing checked pair
// pinned. Unchecked rows are never probed or stamped.
func TestConnectAutoScanChecksCheckedIPsAndSNIs(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	no := false
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{
		{IP: "127.0.0.2", Source: "checked-dead-ip"},
		{IP: "127.0.0.1", Source: "checked-ok-ip"},
		{IP: "203.0.113.9", Source: "unchecked-ip", Selected: &no},
	}
	s.SNISNIs = []SNISNI{
		{Host: "wrong.example.org", Source: "checked-dead-sni"},
		{Host: "example.com", Source: "checked-ok-sni"},
		{Host: "dead.example.com", Source: "unchecked-sni", Selected: &no},
	}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, g Settings) error { started = true; got = g; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called")
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("connect started with pins %q / %q, want 127.0.0.1 / example.com", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if len(stored.SNIIPs) != 3 || len(stored.SNISNIs) != 3 {
		t.Fatalf("auto-scan changed list sizes: %d IPs / %d SNIs", len(stored.SNIIPs), len(stored.SNISNIs))
	}
	if stored.SNIIPs[0].LastAt == "" || stored.SNIIPs[0].LastOK {
		t.Fatalf("checked dead IP was not pinged/stamped failed: %+v", stored.SNIIPs[0])
	}
	if stored.SNIIPs[1].LastAt == "" || !stored.SNIIPs[1].LastOK {
		t.Fatalf("checked healthy IP was not pinged/stamped OK: %+v", stored.SNIIPs[1])
	}
	if stored.SNISNIs[0].LastAt == "" || stored.SNISNIs[0].LastOK {
		t.Fatalf("checked dead SNI was not pinged/stamped failed: %+v", stored.SNISNIs[0])
	}
	if stored.SNISNIs[1].LastAt == "" || !stored.SNISNIs[1].LastOK {
		t.Fatalf("checked healthy SNI was not pinged/stamped OK: %+v", stored.SNISNIs[1])
	}
	if stored.SNIIPs[2].LastAt != "" || stored.SNISNIs[2].LastAt != "" {
		t.Fatalf("unchecked rows were probed/stamped: ip=%+v sni=%+v", stored.SNIIPs[2], stored.SNISNIs[2])
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || !hist[0].OK ||
		hist[0].IP != "127.0.0.1" || hist[0].SNI != "example.com" ||
		hist[0].Probed != 4 || hist[0].Passed != 1 {
		t.Fatalf("history = %+v, want one ok connect run 127.0.0.1/example.com 1/4", hist)
	}
}

// With only checked IPs configured (no checked SNIs), the connect-time
// check pings every checked IP against the profile's fallback SNI; a dead
// pinned IP is replaced by the passing checked IP.
func TestConnectAutoScanIPOnlyChecksAllCheckedIPs(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{
		{IP: "127.0.0.2", Source: "dead-ip"},
		{IP: "127.0.0.1", Source: "ok-ip"},
	}
	s.SNISNIs = nil
	s.SNISelectedIP = "127.0.0.2"
	s.SNISelectedSNI = "example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, g Settings) error { started = true; got = g; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called")
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("IP-only scan pins = %q / %q, want 127.0.0.1 / example.com", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if len(stored.SNIIPs) != 2 || len(stored.SNISNIs) != 0 {
		t.Fatalf("IP-only scan changed lists: %d IPs / %d SNIs", len(stored.SNIIPs), len(stored.SNISNIs))
	}
	if stored.SNIIPs[0].LastAt == "" || stored.SNIIPs[0].LastOK {
		t.Fatalf("checked dead IP not stamped failed: %+v", stored.SNIIPs[0])
	}
	if stored.SNIIPs[1].LastAt == "" || !stored.SNIIPs[1].LastOK {
		t.Fatalf("checked good IP not stamped OK: %+v", stored.SNIIPs[1])
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || !hist[0].OK ||
		hist[0].IP != "127.0.0.1" || hist[0].SNI != "example.com" ||
		hist[0].Probed != 2 || hist[0].Passed != 1 {
		t.Fatalf("IP-only history = %+v, want ok connect run 1/2", hist)
	}
}

// With only checked SNIs configured (no checked IPs), the connect-time
// check pings every checked SNI against the fallback/pinned IP; a dead
// pinned SNI is replaced by the passing checked SNI.
func TestConnectAutoScanSNIOnlyChecksAllCheckedSNIs(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = nil
	s.SNISNIs = []SNISNI{
		{Host: "wrong.example.org", Source: "dead-sni"},
		{Host: "example.com", Source: "ok-sni"},
	}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "wrong.example.org"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, g Settings) error { started = true; got = g; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called")
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("SNI-only scan pins = %q / %q, want 127.0.0.1 / example.com", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if len(stored.SNIIPs) != 0 || len(stored.SNISNIs) != 2 {
		t.Fatalf("SNI-only scan changed lists: %d IPs / %d SNIs", len(stored.SNIIPs), len(stored.SNISNIs))
	}
	if stored.SNISNIs[0].LastAt == "" || stored.SNISNIs[0].LastOK {
		t.Fatalf("checked dead SNI not stamped failed: %+v", stored.SNISNIs[0])
	}
	if stored.SNISNIs[1].LastAt == "" || !stored.SNISNIs[1].LastOK {
		t.Fatalf("checked good SNI not stamped OK: %+v", stored.SNISNIs[1])
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || !hist[0].OK ||
		hist[0].IP != "127.0.0.1" || hist[0].SNI != "example.com" ||
		hist[0].Probed != 2 || hist[0].Passed != 1 {
		t.Fatalf("SNI-only history = %+v, want ok connect run 1/2", hist)
	}
}

func TestConnectAutoScanDisabledLeavesPinsAndStampsAlone(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = false
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1", Source: "test"}}
	s.SNISNIs = []SNISNI{{Host: "example.com", Source: "test"}}
	s.SNISelectedIP = "203.0.113.8"
	s.SNISelectedSNI = "old.example.com"

	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	app.coreStarter = func(p *Profile, s Settings) error { got = s; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got.SNISelectedIP != "203.0.113.8" || got.SNISelectedSNI != "old.example.com" {
		t.Fatalf("disabled auto-scan changed pins to %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if stored.SNIIPs[0].LastAt != "" || stored.SNISNIs[0].LastAt != "" {
		t.Fatalf("disabled auto-scan still probed/stamped rows: %+v %+v", stored.SNIIPs[0], stored.SNISNIs[0])
	}
}

func TestConnectAutoScanFailureKeepsPinsAndContinues(t *testing.T) {
	// Keep the cross-pool fallback pool empty so this test focuses on the
	// checked-pool failure path and exact probe counts.
	withPrebuiltOverrides(t, []string{}, []string{})
	// Reserve then release a port so every probe is refused immediately.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	withSNIScanPort(t, closedPort)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1", Source: "test"}}
	s.SNISNIs = []SNISNI{{Host: "example.com", Source: "test"}}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "example.com"

	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, s Settings) error { started = true; got = s; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect should continue after a failed scan: %v", err)
	}
	if !started {
		t.Fatal("core starter not called after no-success scan")
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("failed scan changed pins to %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if stored.SNISelectedIP != "127.0.0.1" || stored.SNISelectedSNI != "example.com" {
		t.Fatalf("persisted pins changed on failed scan: %q / %q", stored.SNISelectedIP, stored.SNISelectedSNI)
	}
	if len(stored.SNIIPs) != 1 || len(stored.SNISNIs) != 1 {
		t.Fatalf("failed scan changed list sizes: %d/%d", len(stored.SNIIPs), len(stored.SNISNIs))
	}
	if stored.SNIIPs[0].LastOK || stored.SNIIPs[0].LastAt == "" || stored.SNISNIs[0].LastAt == "" {
		t.Fatalf("failed scan did not record failure stamps: %+v %+v", stored.SNIIPs[0], stored.SNISNIs[0])
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || hist[0].OK || hist[0].Probed != 1 || hist[0].Passed != 0 {
		t.Fatalf("failed-scan history = %+v, want one failed connect run 0/1", hist)
	}
}

// When every checked IP/SNI pair fails, the connect-time scan widens to
// the cross-pool fallback (checked + pre-built pools), pins the passing
// fallback pair and leaves the user's checked lists untouched.
func TestConnectAutoScanFallsBackToPrebuiltPool(t *testing.T) {
	withLocalTLSManyNames(t, []string{"good.example.com"})
	withPrebuiltOverrides(t, []string{"127.0.0.1"}, []string{"good.example.com"})
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.2", Source: "checked-dead-ip"}}
	s.SNISNIs = []SNISNI{{Host: "bad.example.com", Source: "checked-dead-sni"}}
	s.SNISelectedIP = "127.0.0.2"
	s.SNISelectedSNI = "bad.example.com"

	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 128))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, g Settings) error { started = true; got = g; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called after fallback auto-scan")
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "good.example.com" {
		t.Fatalf("connect pins = %q / %q, want fallback-selected 127.0.0.1 / good.example.com",
			got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if len(stored.SNIIPs) != 1 || len(stored.SNISNIs) != 1 {
		t.Fatalf("fallback changed checked list sizes: %d IPs / %d SNIs", len(stored.SNIIPs), len(stored.SNISNIs))
	}
	if stored.SNIIPs[0].IP != "127.0.0.2" || stored.SNISNIs[0].Host != "bad.example.com" {
		t.Fatalf("fallback rewrote checked lists: %+v %+v", stored.SNIIPs, stored.SNISNIs)
	}
	if stored.SNIIPs[0].LastOK || stored.SNISNIs[0].LastOK {
		t.Fatalf("failed checked rows stamped OK: %+v %+v", stored.SNIIPs[0], stored.SNISNIs[0])
	}
	if stored.SNISelectedIP != "127.0.0.1" || stored.SNISelectedSNI != "good.example.com" {
		t.Fatalf("persisted pins = %q / %q, want fallback pin", stored.SNISelectedIP, stored.SNISelectedSNI)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || !hist[0].OK ||
		hist[0].IP != "127.0.0.1" || hist[0].SNI != "good.example.com" ||
		hist[0].Passed < 1 || hist[0].Probed <= hist[0].Passed {
		t.Fatalf("fallback history = %+v, want ok connect run selecting 127.0.0.1/good.example.com", hist)
	}
	foundWiden := false
	app.logMu.RLock()
	for _, e := range app.logBuf {
		if e.Source == "spoof" && strings.Contains(e.Message, "across checked and pre-built pools") {
			foundWiden = true
		}
	}
	app.logMu.RUnlock()
	if !foundWiden {
		t.Fatal("fallback log did not report widening across checked and pre-built pools")
	}
}

func TestAutoScanRetryableFailures(t *testing.T) {
	for _, kind := range []string{"timeout", "reset", "network"} {
		if !autoScanRetryableErrorKind(kind) {
			t.Errorf("error kind %q should be retryable", kind)
		}
	}
	for _, kind := range []string{"", "refused", "cert", "alert", "record-header", "dns"} {
		if autoScanRetryableErrorKind(kind) {
			t.Errorf("error kind %q should not be retryable", kind)
		}
	}
	results := []autoScanPairResult{
		{Result: SNIPairResult{IP: "192.0.2.1", SNI: "a.example.com", OK: false, ErrorKind: "timeout"}, ipOrder: 0, sniOrder: 0},
		{Result: SNIPairResult{IP: "192.0.2.2", SNI: "b.example.com", OK: false, ErrorKind: "cert"}, ipOrder: 1, sniOrder: 1},
		{Result: SNIPairResult{IP: "192.0.2.3", SNI: "c.example.com", OK: true}, ipOrder: 2, sniOrder: 2},
		{Result: SNIPairResult{IP: "192.0.2.1", SNI: "a.example.com", OK: false, ErrorKind: "timeout"}, ipOrder: 0, sniOrder: 0},
		{Result: SNIPairResult{IP: "192.0.2.4", SNI: "d.example.com", OK: false, ErrorKind: "reset"}, ipOrder: 3, sniOrder: 3},
	}
	retry := retryableAutoScanPairs(results)
	if len(retry) != 2 || retry[0].IP != "192.0.2.1" || retry[0].SNI != "a.example.com" ||
		retry[1].IP != "192.0.2.4" || retry[1].SNI != "d.example.com" {
		t.Fatalf("retryable pairs = %+v, want deduped timeout/reset failures", retry)
	}
	if retry[1].ipOrder != 3 || retry[1].sniOrder != 3 {
		t.Fatalf("retry kept wrong candidate order: %+v", retry[1])
	}
}

func TestConnectAutoScanManualCancelContinuesWithPriorPins(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(io.Discard, c)
			}(c)
		}
	}()
	withSNIScanPort(t, ln.Addr().(*net.TCPAddr).Port)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1", Source: "test"}}
	s.SNISNIs = []SNISNI{{Host: "example.com", Source: "test"}}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	started := false
	app.coreStarter = func(p *Profile, s Settings) error { started = true; got = s; return nil }

	done := make(chan error, 1)
	go func() { done <- app.Connect(prof.ID) }()
	waitScanRunning(t, app)
	if err := app.CancelSNIScan(); err != nil {
		t.Fatalf("CancelSNIScan: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Connect after manual cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Connect stayed blocked after CancelSNIScan")
	}
	if !started || got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("manual cancel affected connect: started=%v pins=%q/%q", started, got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if stored.SNIIPs[0].LastAt != "" || stored.SNISNIs[0].LastAt != "" {
		t.Fatalf("cancelled auto-scan stamped rows: %+v %+v", stored.SNIIPs[0], stored.SNISNIs[0])
	}
}

func TestConnectAutoScanCancelledByDisconnectAbortsConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(io.Discard, c)
			}(c)
		}
	}()
	withSNIScanPort(t, ln.Addr().(*net.TCPAddr).Port)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1", Source: "test"}}
	s.SNISNIs = []SNISNI{{Host: "example.com", Source: "test"}}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	started := false
	app.coreStarter = func(p *Profile, s Settings) error { started = true; return nil }

	done := make(chan error, 1)
	go func() { done <- app.Connect(prof.ID) }()
	waitScanRunning(t, app)
	if err := app.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errConnectAborted) {
			t.Fatalf("Connect after Disconnect = %v, want errConnectAborted", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Connect stayed blocked after Disconnect cancelled auto-scan")
	}
	if started {
		t.Fatal("cancelled connect still started the core")
	}
	stored := store.GetSettings()
	if stored.SNIIPs[0].LastAt != "" || stored.SNISNIs[0].LastAt != "" {
		t.Fatalf("disconnect-cancelled auto-scan stamped rows: %+v %+v", stored.SNIIPs[0], stored.SNISNIs[0])
	}
	if stored.SNISelectedIP != "127.0.0.1" || stored.SNISelectedSNI != "example.com" {
		t.Fatalf("disconnect-cancelled auto-scan changed pins: %q/%q", stored.SNISelectedIP, stored.SNISelectedSNI)
	}
	waitScanStopped(t, app)
}

func TestConnectAutoScanSkippedWhenSpoofEngineDisabled(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}
	off := false
	s := DefaultSettings()
	s.SystemProxy = false
	s.SpoofEnabled = &off
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1", Source: "test"}}
	s.SNISNIs = []SNISNI{{Host: "example.com", Source: "test"}}
	s.SNISelectedIP = "203.0.113.8"
	s.SNISelectedSNI = "old.example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	var got Settings
	app.coreStarter = func(p *Profile, s Settings) error { got = s; return nil }
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got.SNISelectedIP != "203.0.113.8" || got.SNISelectedSNI != "old.example.com" {
		t.Fatalf("auto-scan ran with spoof engine off: pins %q/%q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	stored := store.GetSettings()
	if stored.SNIIPs[0].LastAt != "" || stored.SNISNIs[0].LastAt != "" {
		t.Fatalf("auto-scan stamped rows with spoof engine off: %+v %+v", stored.SNIIPs[0], stored.SNISNIs[0])
	}
}

// TestSNISchedulerRunScansCheckedMatrixAndPersists pins the scheduler's
// run path: it uses the shared scanner slot, stamps only checked rows,
// pins the fastest passing pair, logs to the spoof source and records a
// newest-first history entry under the scheduler trigger.
func TestSNISchedulerRunScansCheckedMatrixAndPersists(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	no := false
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIIPs = []SNIIP{
		{IP: "203.0.113.9", Source: "unchecked", Selected: &no},
		{IP: "127.0.0.1", Source: "checked"},
	}
	s.SNISNIs = []SNISNI{
		{Host: "wrong.example.org", Source: "checked-fail"},
		{Host: "example.com", Source: "checked-pass"},
		{Host: "dead.example.com", Source: "unchecked", Selected: &no},
	}
	s.SNISelectedIP = "203.0.113.9"
	s.SNISelectedSNI = "wrong.example.org"
	store, _ := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))

	app.sniSchedulerRun("startup", s)

	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("scheduled scan pins = %q / %q, want 127.0.0.1 / example.com", got.SNISelectedIP, got.SNISelectedSNI)
	}
	if len(got.SNIIPs) != 2 || len(got.SNISNIs) != 3 {
		t.Fatalf("scheduled scan changed list sizes: %d IPs / %d SNIs", len(got.SNIIPs), len(got.SNISNIs))
	}
	if got.SNIIPs[0].IsSelected() || got.SNIIPs[0].LastAt != "" || got.SNISNIs[2].IsSelected() || got.SNISNIs[2].LastAt != "" {
		t.Fatalf("scheduled scan touched unchecked rows: ip=%+v sni=%+v", got.SNIIPs[0], got.SNISNIs[2])
	}
	if !got.SNIIPs[1].LastOK || !got.SNISNIs[1].LastOK || got.SNISNIs[0].LastOK {
		t.Fatalf("scheduled scan stamps wrong: ips=%+v snis=%+v", got.SNIIPs, got.SNISNIs)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 {
		t.Fatalf("history lines = %d, want 1", len(hist))
	}
	h := hist[0]
	if h.Trigger != "startup" || !h.OK || h.IP != "127.0.0.1" || h.SNI != "example.com" ||
		h.Probed != 2 || h.Passed != 1 || h.LatencyMs <= 0 {
		t.Fatalf("history entry = %+v, want startup ok 127.0.0.1/example.com 2 probed 1 passed", h)
	}
	st, err := app.ScanSNIStatus()
	if err != nil || st.Running {
		t.Fatalf("shared scan slot after scheduled run = %+v, err=%v", st, err)
	}
	foundSpoofLog := false
	app.logMu.RLock()
	for _, e := range app.logBuf {
		if e.Source == "spoof" && strings.Contains(e.Message, "scheduled SNI scan (startup) selected 127.0.0.1 / example.com") {
			foundSpoofLog = true
		}
	}
	app.logMu.RUnlock()
	if !foundSpoofLog {
		t.Fatal("scheduled SNI scan selection log missing from the spoof source")
	}
}

func TestSNISchedulerRunSkipsWhenEngineDisabled(t *testing.T) {
	off := false
	s := DefaultSettings()
	s.SpoofEnabled = &off
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1"}}
	s.SNISNIs = []SNISNI{{Host: "example.com"}}
	s.SNISelectedIP = "203.0.113.1"
	s.SNISelectedSNI = "old.example.com"
	store, _ := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 32))
	app.sniSchedulerRun("daily", s)
	got := store.GetSettings()
	if got.SNISelectedIP != "203.0.113.1" || got.SNISelectedSNI != "old.example.com" {
		t.Fatalf("disabled-engine scheduled scan changed pins: %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	if got.SNIIPs[0].LastAt != "" || got.SNISNIs[0].LastAt != "" {
		t.Fatalf("disabled-engine scheduled scan stamped rows: %+v %+v", got.SNIIPs[0], got.SNISNIs[0])
	}
	if hist, _ := app.SNIAutoScanHistory(); len(hist) != 0 {
		t.Fatalf("disabled-engine skip recorded history: %+v", hist)
	}
}

func TestSNISchedulerRunSkipsWhileTunnelRunning(t *testing.T) {
	s := DefaultSettings()
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1"}}
	s.SNISNIs = []SNISNI{{Host: "example.com"}}
	s.SNISelectedIP = "203.0.113.1"
	s.SNISelectedSNI = "old.example.com"
	store, _ := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 32))
	app.spoofMgr.mu.Lock()
	app.spoofMgr.running = true
	app.spoofMgr.mu.Unlock()
	app.sniSchedulerRun("network", s)
	got := store.GetSettings()
	if got.SNISelectedIP != "203.0.113.1" || got.SNISelectedSNI != "old.example.com" {
		t.Fatalf("live-tunnel scheduled scan changed pins: %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	if got.SNIIPs[0].LastAt != "" || got.SNISNIs[0].LastAt != "" {
		t.Fatalf("live-tunnel scheduled scan stamped rows: %+v %+v", got.SNIIPs[0], got.SNISNIs[0])
	}
	if hist, _ := app.SNIAutoScanHistory(); len(hist) != 0 {
		t.Fatalf("live-tunnel skip recorded history: %+v", hist)
	}
	found := false
	app.logMu.RLock()
	for _, e := range app.logBuf {
		if e.Source == "spoof" && strings.Contains(e.Message, "scheduled SNI scan (network) skipped: the SNI-spoof tunnel is connected") {
			found = true
		}
	}
	app.logMu.RUnlock()
	if !found {
		t.Fatal("live-tunnel skip was not logged to the spoof source")
	}
}

// TestSNISchedulerStartsOnStartupAndStops exercises the real loop wiring
// (Start/Stop plus the startup trigger) with short test timers.
func TestSNISchedulerStartsOnStartupAndStops(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	oldTick, oldDelay, oldFP := sniSchedulerTick, sniSchedulerStartupDelay, sniSchedulerFingerprint
	sniSchedulerTick = 5 * time.Millisecond
	sniSchedulerStartupDelay = time.Millisecond
	sniSchedulerFingerprint = func() string { return "test-network" }
	t.Cleanup(func() {
		sniSchedulerTick, sniSchedulerStartupDelay, sniSchedulerFingerprint = oldTick, oldDelay, oldFP
	})
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnStartup = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.1"}}
	s.SNISNIs = []SNISNI{{Host: "example.com"}}
	s.SNISelectedIP = "203.0.113.1"
	s.SNISelectedSNI = "old.example.com"
	store, _ := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	app.StartSNIScheduler()
	app.StartSNIScheduler() // idempotent while running

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hist, _ := app.SNIAutoScanHistory(); len(hist) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	app.StopSNIScheduler()
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "startup" || !hist[0].OK {
		t.Fatalf("startup scheduler history = %+v, want one ok startup run", hist)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("startup scheduled scan pins = %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	st, err := app.ScanSNIStatus()
	if err != nil || st.Running {
		t.Fatalf("shared scan slot after scheduler stop = %+v, err=%v", st, err)
	}
}

func waitScanRunning(t *testing.T, app *App) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := app.ScanSNIStatus()
		if st.Running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("auto-scan did not start")
}

func waitScanStopped(t *testing.T, app *App) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := app.ScanSNIStatus()
		if !st.Running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("auto-scan scanner state still running")
}
