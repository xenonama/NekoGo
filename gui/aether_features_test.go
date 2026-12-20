package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- feature 14: Aether multi-SNI list ---

func TestMasqueSNIListNormalizeAndArguments(t *testing.T) {
	names, err := aetherMasqueSNINames("one.example.com, two.example.com,ONE.example.com")
	if err != nil {
		t.Fatalf("aetherMasqueSNINames: %v", err)
	}
	if len(names) != 2 || names[0] != "one.example.com" || names[1] != "two.example.com" {
		t.Fatalf("names = %v", names)
	}
	for _, bad := range []string{"", "one.example.com, 1.2.3.4", "one.example.com, -bad-.example.com"} {
		if _, err := aetherMasqueSNINames(bad); err == nil {
			t.Errorf("aetherMasqueSNINames(%q) accepted invalid input", bad)
		}
	}

	cfg := aetherSettings{Protocol: "masque", MasqueSNI: "one.example.com, two.example.com"}
	if err := normalizeMasqueSNI(&cfg); err != nil {
		t.Fatalf("normalizeMasqueSNI: %v", err)
	}
	if cfg.MasqueSNI != "one.example.com,two.example.com" {
		t.Fatalf("normalized masque sni = %q", cfg.MasqueSNI)
	}
	p := Profile{Protocol: "aether", Name: "a", Address: "162.159.192.1", Port: 2408, Aether: cfg}
	args, _, _ := aetherCoreOf(&p, 57203)
	if got := aetherArgValueOf(args, "--masque-sni"); got != "one.example.com,two.example.com" {
		t.Fatalf("--masque-sni = %q, args = %v", got, args)
	}

	// A single default name still means "no override".
	single := aetherSettings{Protocol: "masque", MasqueSNI: aetherMasqueSNI}
	if err := normalizeMasqueSNI(&single); err != nil {
		t.Fatal(err)
	}
	if single.MasqueSNI != "" {
		t.Errorf("default single name was kept as %q", single.MasqueSNI)
	}
}

func aetherArgValueOf(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestAetherMasqueSNIHealthPerName(t *testing.T) {
	oldResolve, oldProbe := aetherSNIResolveHook, aetherSNIProbeHook
	t.Cleanup(func() {
		aetherSNIResolveHook = oldResolve
		aetherSNIProbeHook = oldProbe
	})
	aetherSNIResolveHook = func(_ context.Context, host string) (string, error) {
		if host == "bad.example.com" {
			return "", fmt.Errorf("no A record")
		}
		return "198.51.100.7", nil
	}
	aetherSNIProbeHook = func(_ context.Context, ip, sni string) SNIPairResult {
		if sni == "slow.example.com" {
			return SNIPairResult{OK: false, ErrorKind: "tls", Error: "handshake failed", LatencyMs: 12}
		}
		return SNIPairResult{OK: true, LatencyMs: 20, TLSVersion: "TLS 1.3"}
	}
	a := &App{}
	got, err := a.AetherMasqueSNIHealth("good.example.com, bad.example.com, slow.example.com")
	if err != nil {
		t.Fatalf("AetherMasqueSNIHealth: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d results, want 3", len(got))
	}
	if !got[0].OK || got[0].IP != "198.51.100.7" || got[0].TLS == "" {
		t.Errorf("good result = %+v", got[0])
	}
	if got[1].OK || got[1].ErrorKind != "dns" {
		t.Errorf("bad result = %+v", got[1])
	}
	if got[2].OK || got[2].ErrorKind != "tls" || got[2].Error == "" {
		t.Errorf("slow result = %+v", got[2])
	}
	// Blank value checks the core default name.
	def, err := a.AetherMasqueSNIHealth("")
	if err != nil || len(def) != 1 || def[0].Name != aetherMasqueSNI {
		t.Fatalf("default health = %+v, %v", def, err)
	}
	if _, err := a.AetherMasqueSNIHealth("1.2.3.4"); err == nil {
		t.Error("IP literal accepted as a masque sni list")
	}
}

// --- feature 15: scan scheduler, ranking, history, apply-best ---

func TestAetherScanRankingAndApplyBest(t *testing.T) {
	now := time.Now()
	list := []AetherScanResult{
		{Endpoint: "1.1.1.1:443", Host: "1.1.1.1", Port: 443, Protocol: "wg", Error: "timeout"},
		{Endpoint: "2.2.2.2:443", Host: "2.2.2.2", Port: 443, Protocol: "wg", LatencyMs: 80, LastScannedAt: &now},
		{Endpoint: "3.3.3.3:443", Host: "3.3.3.3", Port: 443, Protocol: "wg", LatencyMs: 30, LastScannedAt: &now},
	}
	ranked := aetherScanRanked(list)
	if ranked[0].Endpoint != "3.3.3.3:443" || ranked[0].Rank != 1 ||
		ranked[1].Endpoint != "2.2.2.2:443" || ranked[1].Rank != 2 ||
		ranked[2].Endpoint != "1.1.1.1:443" || ranked[2].Rank != 3 {
		t.Fatalf("ranking = %+v", ranked)
	}
	// The persisted order is untouched by ranking.
	if list[0].Endpoint != "1.1.1.1:443" {
		t.Errorf("ranked mutated the source list")
	}

	a := &App{}
	settings := Settings{AetherApplyBestOnConnect: true, AetherScanResults: list}
	p := Profile{ID: "x", Protocol: "aether", Address: "9.9.9.9", Port: 1, Aether: aetherSettings{Protocol: "wg"}}
	got := a.applyBestAetherScanOnConnect(p, settings)
	if got.Address != "3.3.3.3" || got.Port != 443 {
		t.Fatalf("apply-best chose %s:%d", got.Address, got.Port)
	}
	if p.Address != "9.9.9.9" {
		t.Errorf("apply-best mutated the stored profile")
	}
	settings.AetherApplyBestOnConnect = false
	if got := a.applyBestAetherScanOnConnect(p, settings); got.Address != "9.9.9.9" {
		t.Errorf("apply-best ran while disabled")
	}
	// Protocol mismatch is skipped.
	masque := p
	masque.Aether.Protocol = "masque"
	if got := a.applyBestAetherScanOnConnect(masque, Settings{AetherApplyBestOnConnect: true, AetherScanResults: list}); got.Address != "9.9.9.9" {
		t.Errorf("apply-best chose a wg result for a masque profile")
	}
}

func TestAetherSchedulerRunRecordsHistory(t *testing.T) {
	a, _ := newAetherScanTestApp(t)
	withAetherScanRunner(t, func(_ *App, _ context.Context, p Profile) (*AetherScanResult, error) {
		return &AetherScanResult{Host: "162.159.192.7", Port: 2408, LatencyMs: 42}, nil
	})
	if _, err := a.SaveProfile(Profile{Name: "WARP", Protocol: "aether", Address: "162.159.192.1", Port: 2408}); err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	s := a.store.GetSettings()
	s.AetherScanOnStartup = true
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	a.aetherSchedulerRun("startup", s)
	res, err := a.AetherRankedScanResults()
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Endpoint != "162.159.192.7:2408" || res[0].Rank != 1 {
		t.Fatalf("ranked results = %+v", res)
	}
	hist, err := a.AetherScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "startup" || !hist[0].OK {
		t.Fatalf("history = %+v", hist)
	}
	if got := a.store.GetSettings().AetherScanHistory; len(got) != 1 {
		t.Fatalf("history not persisted: %+v", got)
	}
}

// --- feature 16: chain exit map ---

func TestChainExitMapIdleAndASNSplit(t *testing.T) {
	a := &App{}
	res, err := a.ChainExitMap(0)
	if err != nil {
		t.Fatalf("ChainExitMap: %v", err)
	}
	if res.Running || len(res.Legs) != 0 {
		t.Fatalf("idle chain exit map = %+v", res)
	}
	asn, org := splitASNOrg("AS13335 Cloudflare, Inc.")
	if asn != "AS13335" || org != "Cloudflare, Inc." {
		t.Fatalf("splitASNOrg = %q / %q", asn, org)
	}
	asn, org = splitASNOrg("Some Network")
	if asn != "" || org != "Some Network" {
		t.Fatalf("splitASNOrg fallback = %q / %q", asn, org)
	}
}

// --- feature 17: encrypted identity export/import ---

func TestAetherIdentityExportImportRoundTrip(t *testing.T) {
	dir := t.TempDir()
	oldHook := aetherWorkDirHook
	aetherWorkDirHook = func() string { return dir }
	t.Cleanup(func() { aetherWorkDirHook = oldHook })

	wg := aetherKeyWgFile
	content := "device_id = \"abc\"\nipv4 = \"172.16.0.2\"\n"
	if err := os.WriteFile(filepath.Join(dir, wg), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignore me"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{store: &ConfigStore{}}
	blob, err := a.AetherExportIdentity("correct horse battery")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if strings.Contains(blob, base64.StdEncoding.EncodeToString([]byte(content))) {
		t.Fatal("export blob contains plaintext identity")
	}
	if _, err := a.AetherExportIdentity("short"); err == nil {
		t.Error("short passphrase accepted")
	}

	// Wipe the work dir, then import the package.
	dest := t.TempDir()
	aetherWorkDirHook = func() string { return dest }
	res, err := a.AetherImportIdentity(blob, "wrong passphrase here")
	if err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	if len(res.Files) != 0 {
		t.Fatalf("wrong passphrase installed files: %+v", res)
	}
	res, err = a.AetherImportIdentity(blob, "correct horse battery")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Count != 1 || res.Files[0] != wg {
		t.Fatalf("import result = %+v", res)
	}
	got, err := os.ReadFile(filepath.Join(dest, wg))
	if err != nil || string(got) != content {
		t.Fatalf("imported content = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "notes.txt")); !os.IsNotExist(err) {
		t.Errorf("non-identity file was imported")
	}
	// Tampering is rejected and leaves installed identities untouched.
	raw, _ := base64.StdEncoding.DecodeString(blob)
	raw[len(raw)-1] ^= 0xff
	if _, err := a.AetherImportIdentity(base64.StdEncoding.EncodeToString(raw), "correct horse battery"); err == nil {
		t.Error("tampered package accepted")
	}
	after, _ := os.ReadFile(filepath.Join(dest, wg))
	if string(after) != content {
		t.Errorf("failed import changed installed identity")
	}
}

// --- feature 19: Tor bridge refresh ---

func TestTorBridgeMoatFetchValidateAndCache(t *testing.T) {
	oldClient, oldMoat, oldNow := torBridgeHTTPClient, torBridgeMoat, torBridgeNow
	t.Cleanup(func() {
		torBridgeHTTPClient = oldClient
		torBridgeMoat = oldMoat
		torBridgeNow = oldNow
	})
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	torBridgeNow = func() time.Time { return now }
	calls := 0
	fp := "A1B2C3D4E5F60718293A4B5C6D7E8F9012345678"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost {
			t.Errorf("moat method = %s", r.Method)
		}
		fmt.Fprintf(w, `{"data":[
			{"transport":"obfs4","ip":"198.51.100.7","port":443,"fingerprint":%q,"args":{"cert":"%s","iat-mode":"0"}},
			{"transport":"snowflake","ip":"192.0.2.5","port":80,"fingerprint":%q,"args":{"url":"https://snowflake-broker.torproject.net/","fronts":"cdn.example"}},
			{"transport":"obfs4","ip":"203.0.113.9","port":443,"fingerprint":%q,"args":{"iat-mode":"0"}},
			{"transport":"meek","ip":"203.0.113.10","port":443,"fingerprint":%q}
		]}`, fp, testOnlyBridgeCert, fp, fp, fp)
	}))
	defer srv.Close()
	torBridgeMoat = srv.URL
	torBridgeHTTPClient = srv.Client()

	a, _ := newAetherScanTestApp(t)
	res, err := a.TorBridgeRefresh(false)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if res.Obfs4 != 1 || res.Snowflake != 1 || len(res.Lines) != 2 {
		t.Fatalf("refresh result = %+v", res)
	}
	if res.FromCache || res.Sources[0].Lines != 4 || res.Sources[0].Error != "" {
		t.Fatalf("source info = %+v", res.Sources)
	}
	// The obfs4 line without cert= and the meek line were rejected.
	for _, line := range res.Lines {
		if strings.Contains(line, "203.0.113") {
			t.Errorf("unvalidated line kept: %q", line)
		}
	}
	// Fresh cache serves without another request.
	cached, err := a.TorBridgeRefresh(false)
	if err != nil {
		t.Fatal(err)
	}
	if !cached.FromCache || calls != 1 {
		t.Fatalf("cache not used: calls=%d fromCache=%v", calls, cached.FromCache)
	}
	// Past TTL fetches again.
	now = now.Add(7 * time.Hour)
	refreshed, err := a.TorBridgeRefresh(false)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.FromCache || calls != 2 {
		t.Fatalf("expired cache not refreshed: calls=%d fromCache=%v", calls, refreshed.FromCache)
	}
	// Status reports age without fetching.
	status, err := a.TorBridgeStatus()
	if err != nil || status.AgeSeconds != 0 || len(status.Lines) != 2 {
		t.Fatalf("status = %+v, %v", status, err)
	}

	// Apply stores the chosen lines as the user's own bridge list.
	if err := a.ApplyTorBridges(res.Lines); err != nil {
		t.Fatalf("apply: %v", err)
	}
	s := a.store.GetSettings()
	if s.ChainTorBridges != "own" || strings.Count(s.ChainTorBridgeLines, "\n") != 1 {
		t.Fatalf("applied settings = %q / %q", s.ChainTorBridges, s.ChainTorBridgeLines)
	}
}

func TestTorBridgeSnowflakePluginArgs(t *testing.T) {
	exe, _ := torDaemonTestTree(t)
	s := torDaemonTestSettings(t, "own",
		"snowflake 192.0.2.5:80 "+torTestFP+" url=https://snowflake-broker.torproject.net/ fronts=cdn.example")
	args, _, err := torDaemonArgs(exe, s, 58200, 59200, filepath.Join(t.TempDir(), "tor-state"))
	if err != nil {
		t.Fatalf("torDaemonArgs: %v", err)
	}
	var plugin string
	for _, p := range torArgValues(args, "--ClientTransportPlugin") {
		if strings.HasPrefix(p, "snowflake exec ") {
			plugin = p
		}
	}
	if plugin == "" {
		t.Fatalf("no snowflake plugin in %v", args)
	}
	for _, want := range []string{"snowflake-client.exe", "-url https://snowflake-broker.torproject.net/", "-fronts cdn.example"} {
		if !strings.Contains(plugin, want) {
			t.Errorf("snowflake plugin %q missing %q", plugin, want)
		}
	}
}
