package main

// Tests for the both-lists-empty SNI auto-scan pre-built list flow
// (sni_prebuilt.go / sni_autoscan_prebuilt.go): complete embedded lists,
// no 32-entry truncation, AutoAdded markers, seeding/reset/merge behavior
// and frontend wiring.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func withPrebuiltOverrides(t *testing.T, ips, snis []string) {
	t.Helper()
	oldIPs, oldSNIs := sniPrebuiltIPsOverride, sniPrebuiltSNIsOverride
	sniPrebuiltIPsOverride = ips
	sniPrebuiltSNIsOverride = snis
	t.Cleanup(func() {
		sniPrebuiltIPsOverride = oldIPs
		sniPrebuiltSNIsOverride = oldSNIs
	})
}

// withLocalTLSManyNames starts a local TLS server whose certificate is
// valid for every name in names (plus 127.0.0.1) and routes scan probes
// to it through the shared local-TLS test hooks.
func withLocalTLSManyNames(t *testing.T, names []string) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "prebuilt-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              names,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	addr := srv.Listener.Addr().(*net.TCPAddr)
	oldPort := sniScanPortOverride
	sniScanPortOverride = addr.Port
	oldRoots := sniScanTestRootCAs
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	sniScanTestRootCAs = func() *x509.CertPool { return pool }
	t.Cleanup(func() {
		sniScanPortOverride = oldPort
		sniScanTestRootCAs = oldRoots
	})
	return srv
}

func TestSNIPrebuiltListsCompleteAndParsed(t *testing.T) {
	ips := sniPrebuiltIPs()
	// Each of the 15 embedded CIDRs expands into sniPrebuiltIPsPerCIDR
	// sampled usable addresses, starting with the block's first usable IP.
	firstUsable := []string{
		"104.16.0.1", "104.24.0.1", "103.21.244.1", "173.245.48.1",
		"103.31.4.1", "108.162.192.1", "188.114.96.1", "172.64.0.1",
		"103.22.200.1", "141.101.64.1", "190.93.240.1", "197.234.240.1",
		"198.41.128.1", "162.158.0.1", "131.0.72.1",
	}
	if want := len(firstUsable) * sniPrebuiltIPsPerCIDR; len(ips) != want {
		t.Fatalf("embedded pre-built IPs = %d, want %d sampled addresses", len(ips), want)
	}
	for i, want := range firstUsable {
		if got := ips[i*sniPrebuiltIPsPerCIDR]; got != want {
			t.Fatalf("embedded pre-built CIDR %d first address = %q, want %q", i, got, want)
		}
	}
	snis := sniPrebuiltSNIs()
	if len(snis) < 189 {
		t.Fatalf("embedded pre-built SNIs = %d, want at least the complete 189-domain list", len(snis))
	}
	seenIP := map[string]bool{}
	for _, ip := range ips {
		if net.ParseIP(ip).To4() == nil || seenIP[ip] {
			t.Fatalf("invalid or duplicate embedded IP %q", ip)
		}
		if !isCloudflareIP(ip) {
			t.Fatalf("embedded pre-built IP %q is outside the Cloudflare ranges", ip)
		}
		seenIP[ip] = true
	}
	seenSNI := map[string]bool{}
	hasCloudflareNet := false
	for _, host := range snis {
		if host == "" || host != normalizeFakeSNI(host) || seenSNI[host] {
			t.Fatalf("invalid, unnormalized or duplicate embedded SNI %q", host)
		}
		seenSNI[host] = true
		if host == "cloudflare.net" {
			hasCloudflareNet = true
		}
	}
	if !hasCloudflareNet {
		t.Fatal("embedded pre-built SNI list is missing cloudflare.net")
	}

	// Accessors hand out fresh copies.
	ips[0] = "mutated"
	if sniPrebuiltIPs()[0] != "104.16.0.1" {
		t.Fatal("sniPrebuiltIPs aliased its embedded slice")
	}
	snis[0] = "mutated.example.com"
	if sniPrebuiltSNIs()[0] == "mutated.example.com" {
		t.Fatal("sniPrebuiltSNIs aliased its embedded slice")
	}

	// Parser mirrors seed.rs first-usable rules for the first sample,
	// expands larger blocks into evenly-spaced usable samples, and has no
	// 200/8 entry cap.
	parsedIPs := parseSNIPrebuiltIPList("\ufeff# comment\n192.0.2.5/32\n192.0.2.0/31\n192.0.2.0/30\n198.51.100.7\n192.0.2.5\n198.51.100.0/24\nnot-an-ip\n")
	wantParsed := strings.Join([]string{
		"192.0.2.5", "192.0.2.0", "192.0.2.1", "192.0.2.2", "198.51.100.7",
		"198.51.100.1", "198.51.100.51", "198.51.100.102", "198.51.100.152",
		"198.51.100.203", "198.51.100.254",
	}, ",")
	if got := strings.Join(parsedIPs, ","); got != wantParsed {
		t.Fatalf("parsed IPs = %s, want %s", got, wantParsed)
	}
	// A /24 caps at the configured sample count, never materialising the
	// whole block; a /30 has only two usable hosts.
	if got := prebuiltIPsForBlock(0x0a000000, 24, 6); len(got) != 6 {
		t.Fatalf("/24 samples = %d, want 6", len(got))
	}
	if got := prebuiltIPsForBlock(0xc0000200, 30, 6); len(got) != 2 {
		t.Fatalf("/30 samples = %d, want 2 usable hosts", len(got))
	}
	var many strings.Builder
	for i := 0; i < 250; i++ {
		fmt.Fprintf(&many, "Host%03d.Example.COM.\n", i)
	}
	parsedSNIs := parseSNIPrebuiltSNIList(many.String())
	if len(parsedSNIs) != 250 {
		t.Fatalf("parsed SNIs = %d, want all 250 (no seed cap)", len(parsedSNIs))
	}
	if parsedSNIs[0] != "host000.example.com" {
		t.Fatalf("parsed SNI[0] = %q, want normalized host000.example.com", parsedSNIs[0])
	}
}

func TestSNIAutoScanPrebuiltPendingOnlyBothEmptyAndEnabled(t *testing.T) {
	no := false
	cases := []struct {
		name string
		s    Settings
		want bool
	}{
		{"enabled both empty", Settings{SNIAutoScanOnConnect: true}, true},
		{"disabled both empty", Settings{}, false},
		{"enabled with IP only", Settings{SNIAutoScanOnConnect: true, SNIIPs: []SNIIP{{IP: "127.0.0.1"}}}, false},
		{"enabled with SNI only", Settings{SNIAutoScanOnConnect: true, SNISNIs: []SNISNI{{Host: "example.com"}}}, false},
		{"enabled with unchecked entries", Settings{
			SNIAutoScanOnConnect: true,
			SNIIPs:               []SNIIP{{IP: "127.0.0.1", Selected: &no}},
			SNISNIs:              []SNISNI{{Host: "example.com", Selected: &no}},
		}, false},
	}
	for _, tc := range cases {
		if got := sniAutoScanPrebuiltPending(tc.s); got != tc.want {
			t.Errorf("%s: pending = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Candidate generation must cover the complete lists with no 32-entry cap.
func TestSNIAutoScanPrebuiltCandidatePairsNotCapped(t *testing.T) {
	ips := make([]string, 40)
	snis := make([]string, 45)
	for i := range ips {
		ips[i] = fmt.Sprintf("192.0.2.%d", i+1)
	}
	for i := range snis {
		snis[i] = fmt.Sprintf("h%02d.example.com", i)
	}
	pairs := autoScanPrebuiltCandidatePairs(ips, snis, ips[0], snis[0], nil)
	if want := len(ips) + len(snis) - 1; len(pairs) != want {
		t.Fatalf("candidate pairs = %d, want %d (complete lists, no 32 cap)", len(pairs), want)
	}
	seen := map[string]bool{}
	for _, p := range pairs {
		if seen[autoScanPairKey(p.IP, p.SNI)] {
			t.Fatalf("duplicate candidate pair %s / %s", p.IP, p.SNI)
		}
		seen[autoScanPairKey(p.IP, p.SNI)] = true
	}
}

func TestConnectAutoScanPrebuiltBothEmptyAppendsEveryPassingEntry(t *testing.T) {
	const count = 40
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("prebuilt%02d.example.com", i)
	}
	withLocalTLSManyNames(t, names)
	withPrebuiltOverrides(t, []string{"127.0.0.1"}, names)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = nil
	s.SNISNIs = nil
	s.SNISelectedIP = ""
	s.SNISelectedSNI = ""
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 512))
	var startedSettings Settings
	started := false
	app.coreStarter = func(p *Profile, got Settings) error {
		started = true
		startedSettings = got
		return nil
	}
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called after pre-built auto-scan")
	}

	got := store.GetSettings()
	if len(got.SNIIPs) != 1 {
		t.Fatalf("SNIIPs = %d entries, want the 1 passing pre-built IP", len(got.SNIIPs))
	}
	ip := got.SNIIPs[0]
	if ip.IP != "127.0.0.1" || !ip.AutoAdded || !ip.IsSelected() || ip.Source != "auto-scan" || !ip.LastOK || ip.LastMs <= 0 || ip.LastAt == "" {
		t.Fatalf("auto-added IP entry = %+v, want checked, stamped, AutoAdded passing pre-built IP", ip)
	}
	if len(got.SNISNIs) != count {
		t.Fatalf("SNISNIs = %d entries, want all %d passing pre-built SNIs (no 32 cap)", len(got.SNISNIs), count)
	}
	for i, e := range got.SNISNIs {
		if e.Host != names[i] {
			t.Fatalf("SNISNIs[%d] = %q, want %q in pre-built order", i, e.Host, names[i])
		}
		if !e.AutoAdded || !e.IsSelected() || e.Source != "auto-scan" || !e.LastOK || e.LastMs <= 0 || e.LastAt == "" {
			t.Fatalf("auto-added SNI[%d] = %+v, want checked, stamped, AutoAdded", i, e)
		}
	}
	if got.SNISelectedIP != "127.0.0.1" {
		t.Fatalf("pinned IP = %q, want 127.0.0.1", got.SNISelectedIP)
	}
	pinSNI := got.SNISelectedSNI
	pinFound := false
	for _, e := range got.SNISNIs {
		if e.Host == pinSNI && e.IsSelected() {
			pinFound = true
		}
	}
	if pinSNI == "" || !pinFound {
		t.Fatalf("pinned SNI = %q, want a checked auto-added pre-built SNI", pinSNI)
	}
	if startedSettings.SNISelectedIP != got.SNISelectedIP || startedSettings.SNISelectedSNI != got.SNISelectedSNI {
		t.Fatalf("connect used stale pins %q / %q, want %q / %q",
			startedSettings.SNISelectedIP, startedSettings.SNISelectedSNI, got.SNISelectedIP, got.SNISelectedSNI)
	}
	if got.SNISelectionRev <= 0 {
		t.Fatalf("SNISelectionRev = %d, want bumped after auto-added entries", got.SNISelectionRev)
	}

	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || !hist[0].OK ||
		hist[0].IP != "127.0.0.1" || hist[0].SNI != pinSNI ||
		hist[0].Probed != count || hist[0].Passed != count || hist[0].LatencyMs <= 0 {
		t.Fatalf("history = %+v, want one ok connect run %s / %s %d/%d", hist, "127.0.0.1", pinSNI, count, count)
	}
	st, err := app.ScanSNIStatus()
	if err != nil || st.Running {
		t.Fatalf("shared scanner state after pre-built scan = %+v, err=%v", st, err)
	}
	foundLog := false
	app.logMu.RLock()
	for _, e := range app.logBuf {
		if e.Source == "spoof" && strings.Contains(e.Message, "added 1 IP(s), 40 SNI(s) from the pre-built list") {
			foundLog = true
		}
	}
	app.logMu.RUnlock()
	if !foundLog {
		t.Fatal("connect log missing the pre-built auto-scan added-entries line")
	}
}

// A dead first diagonal pair (IP unreachable AND SNI rejected) must not
// stop the pre-built scan: the anchor discovery advances along the
// pre-built diagonal until a working pair appears and completes both
// dimensions from it.
func TestConnectAutoScanPrebuiltDeadFirstAnchorAdvancesDiagonal(t *testing.T) {
	withLocalTLSManyNames(t, []string{"good.example.com"})
	withPrebuiltOverrides(t,
		[]string{"127.0.0.2", "127.0.0.1"},
		[]string{"bad.example.com", "good.example.com"},
	)
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = nil
	s.SNISNIs = nil
	s.SNISelectedIP = ""
	s.SNISelectedSNI = ""
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 256))
	started := false
	app.coreStarter = func(p *Profile, got Settings) error {
		started = true
		return nil
	}
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called after diagonal pre-built scan")
	}
	got := store.GetSettings()
	if len(got.SNIIPs) != 1 || got.SNIIPs[0].IP != "127.0.0.1" || !got.SNIIPs[0].AutoAdded {
		t.Fatalf("SNIIPs = %+v, want only the passing 127.0.0.1 auto-added", got.SNIIPs)
	}
	if len(got.SNISNIs) != 1 || got.SNISNIs[0].Host != "good.example.com" || !got.SNISNIs[0].AutoAdded {
		t.Fatalf("SNISNIs = %+v, want only the passing good.example.com auto-added", got.SNISNIs)
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "good.example.com" {
		t.Fatalf("pins = %q / %q, want the passing diagonal pair", got.SNISelectedIP, got.SNISelectedSNI)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	// First diagonal pass probes 3 unique pairs (all failing); the
	// completion pass adds 1 more unique passing pair.
	if len(hist) != 1 || hist[0].Trigger != "connect" || !hist[0].OK || hist[0].Probed != 4 || hist[0].Passed != 1 {
		t.Fatalf("history = %+v, want one ok connect run 1/4", hist)
	}
}

// withBlackholeSNIPort routes scan probes to a TCP listener that accepts
// and never completes a TLS handshake, so probes block until cancelled or
// the scan budget expires.
func withBlackholeSNIPort(t *testing.T) {
	t.Helper()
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
}

func TestConnectAutoScanPrebuiltCancelledByDisconnectAbortsConnect(t *testing.T) {
	withBlackholeSNIPort(t)
	withPrebuiltOverrides(t, []string{"127.0.0.1"}, []string{"example.com", "example.org"})
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = nil
	s.SNISNIs = nil
	s.SNISelectedIP = "198.51.100.9"
	s.SNISelectedSNI = "keep.example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	started := false
	app.coreStarter = func(p *Profile, got Settings) error { started = true; return nil }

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
		t.Fatal("Connect stayed blocked after Disconnect cancelled pre-built auto-scan")
	}
	if started {
		t.Fatal("cancelled connect still started the core")
	}
	stored := store.GetSettings()
	if len(stored.SNIIPs) != 0 || len(stored.SNISNIs) != 0 {
		t.Fatalf("disconnect-cancelled pre-built scan added entries: %d IPs / %d SNIs", len(stored.SNIIPs), len(stored.SNISNIs))
	}
	if stored.SNISelectedIP != "198.51.100.9" || stored.SNISelectedSNI != "keep.example.com" {
		t.Fatalf("disconnect-cancelled pre-built scan changed pins: %q / %q", stored.SNISelectedIP, stored.SNISelectedSNI)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 0 {
		t.Fatalf("aborted pre-built scan recorded history: %+v", hist)
	}
	waitScanStopped(t, app)
}

func TestConnectAutoScanPrebuiltTimeoutContinuesWithEmptyLists(t *testing.T) {
	withBlackholeSNIPort(t)
	withPrebuiltOverrides(t, []string{"127.0.0.1", "127.0.0.2"}, []string{"example.com", "example.org"})
	oldBudget := sniPrebuiltAutoScanBudget
	sniPrebuiltAutoScanBudget = 200 * time.Millisecond
	t.Cleanup(func() { sniPrebuiltAutoScanBudget = oldBudget })
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = nil
	s.SNISNIs = nil
	s.SNISelectedIP = "198.51.100.9"
	s.SNISelectedSNI = "keep.example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 64))
	started := false
	var startedSettings Settings
	app.coreStarter = func(p *Profile, got Settings) error {
		started = true
		startedSettings = got
		return nil
	}
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect should continue after a timed-out pre-built scan: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called after timed-out pre-built scan")
	}
	if startedSettings.SNISelectedIP != "198.51.100.9" || startedSettings.SNISelectedSNI != "keep.example.com" {
		t.Fatalf("connect used changed pins %q / %q after timeout", startedSettings.SNISelectedIP, startedSettings.SNISelectedSNI)
	}
	got := store.GetSettings()
	if len(got.SNIIPs) != 0 || len(got.SNISNIs) != 0 {
		t.Fatalf("timed-out pre-built scan added entries: %d IPs / %d SNIs", len(got.SNIIPs), len(got.SNISNIs))
	}
	if got.SNISelectedIP != "198.51.100.9" || got.SNISelectedSNI != "keep.example.com" {
		t.Fatalf("timed-out pre-built scan changed pins: %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || hist[0].OK || hist[0].Error != "timed out; no working pair" {
		t.Fatalf("timeout history = %+v, want one failed connect run with timeout error", hist)
	}
	waitScanStopped(t, app)
}

func TestConnectAutoScanPrebuiltBothEmptyNoPassingKeepsPinsAndContinues(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	withSNIScanPort(t, closedPort)
	withPrebuiltOverrides(t, []string{"127.0.0.1", "127.0.0.2"}, []string{"example.com", "dead.example.com"})
	if runtime.GOOS == "windows" {
		withElevated(t, true)
	}

	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = nil
	s.SNISNIs = nil
	s.SNISelectedIP = "198.51.100.9"
	s.SNISelectedSNI = "keep.example.com"
	store, prof := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 128))
	started := false
	var startedSettings Settings
	app.coreStarter = func(p *Profile, got Settings) error {
		started = true
		startedSettings = got
		return nil
	}
	if err := app.Connect(prof.ID); err != nil {
		t.Fatalf("Connect should continue after a failed pre-built scan: %v", err)
	}
	if !started {
		t.Fatal("core starter was not called after no-success pre-built scan")
	}
	got := store.GetSettings()
	if len(got.SNIIPs) != 0 || len(got.SNISNIs) != 0 {
		t.Fatalf("failed pre-built scan added entries: %d IPs / %d SNIs", len(got.SNIIPs), len(got.SNISNIs))
	}
	if got.SNISelectedIP != "198.51.100.9" || got.SNISelectedSNI != "keep.example.com" ||
		startedSettings.SNISelectedIP != "198.51.100.9" || startedSettings.SNISelectedSNI != "keep.example.com" {
		t.Fatalf("failed pre-built scan changed pins: %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "connect" || hist[0].OK || hist[0].Probed != 4 || hist[0].Passed != 0 {
		t.Fatalf("failed pre-built history = %+v, want one failed connect run 0/4", hist)
	}
}

// With a non-empty list the both-empty pre-built flow must not run: the
// existing checked-entry scheduler path stamps only checked rows, never
// touches unchecked rows, never changes list sizes and appends nothing.
func TestPrebuiltFlowDoesNotFireWhenListsNonEmpty(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	withPrebuiltOverrides(t, []string{"127.0.0.1"}, []string{"example.com"})

	no := false
	s := DefaultSettings()
	s.SystemProxy = false
	s.SNIAutoScanOnConnect = true
	s.SNIIPs = []SNIIP{{IP: "127.0.0.2", Source: "user-unchecked", Selected: &no}}
	s.SNISNIs = []SNISNI{{Host: "dead.example.com", Source: "user-unchecked", Selected: &no}}
	s.SNISelectedIP = "127.0.0.1"
	s.SNISelectedSNI = "example.com"
	store, _ := newAutoScanStore(t, s)
	app := NewApp(store, make(chan LogEntry, 128))

	app.sniSchedulerRun("startup", s)

	got := store.GetSettings()
	if len(got.SNIIPs) != 1 || len(got.SNISNIs) != 1 {
		t.Fatalf("non-empty lists changed size: %d IPs / %d SNIs", len(got.SNIIPs), len(got.SNISNIs))
	}
	if got.SNIIPs[0].IP != "127.0.0.2" || got.SNIIPs[0].AutoAdded || got.SNIIPs[0].LastAt != "" ||
		got.SNISNIs[0].Host != "dead.example.com" || got.SNISNIs[0].AutoAdded || got.SNISNIs[0].LastAt != "" {
		t.Fatalf("unchecked rows were probed/stamped or auto-added: ips=%+v snis=%+v", got.SNIIPs, got.SNISNIs)
	}
	hist, err := app.SNIAutoScanHistory()
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Trigger != "startup" || !hist[0].OK || hist[0].Probed != 1 || hist[0].Passed != 1 {
		t.Fatalf("non-empty scheduler history = %+v, want checked fallback run 1/1", hist)
	}
}

func TestSeedSNIDefaultsSkipsWhenPrebuiltPending(t *testing.T) {
	s := Settings{SNIAutoScanOnConnect: true}
	if seedSNIDefaults(&s) {
		t.Fatal("seedSNIDefaults seeded while both lists were empty with Auto-Scan on")
	}
	if len(s.SNIIPs) != 0 || len(s.SNISNIs) != 0 {
		t.Fatalf("seed filled pre-built pending lists: %d IPs / %d SNIs", len(s.SNIIPs), len(s.SNISNIs))
	}
	// A non-empty list keeps the old gap-filling seed behavior.
	partial := Settings{SNIAutoScanOnConnect: true, SNISNIs: []SNISNI{{Host: "mine.example.com"}}}
	if !seedSNIDefaults(&partial) || len(partial.SNIIPs) == 0 || len(partial.SNISNIs) != 1 {
		t.Fatalf("partial seed = %+v, want only the empty IP list filled", partial)
	}

	// Reloading a saved config with Auto-Scan on and both lists empty must
	// keep them empty so the pre-built scan can run on the next connect.
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	saved := store.GetSettings()
	saved.SNIAutoScanOnConnect = true
	saved.SNIIPs = nil
	saved.SNISNIs = nil
	if err := store.SaveSettings(saved); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.GetSettings()
	if len(got.SNIIPs) != 0 || len(got.SNISNIs) != 0 {
		t.Fatalf("reload seeded pre-built pending lists: %d IPs / %d SNIs", len(got.SNIIPs), len(got.SNISNIs))
	}
	if !sniAutoScanPrebuiltPending(got) {
		t.Fatal("reloaded pre-built pending config no longer pending")
	}
}

func TestResetSNIDefaultsDropsAutoAddedEntries(t *testing.T) {
	s := DefaultSettings()
	s.SNIIPs = append(s.SNIIPs, SNIIP{
		IP: "203.0.113.50", Source: "auto-scan", Selected: selTrue(), AutoAdded: true, LastOK: true, LastAt: "then",
	})
	s.SNISNIs = append(s.SNISNIs, SNISNI{
		Host: "auto-added.example.com", Source: "auto-scan", Selected: selTrue(), AutoAdded: true, LastOK: true, LastAt: "then",
	})
	resetSNIDefaults(&s)
	if len(s.SNIIPs) != len(defaultCloudflareIPs) || len(s.SNISNIs) != len(defaultDecoySNIs) {
		t.Fatalf("reset sizes = %d IPs / %d SNIs, want curated defaults", len(s.SNIIPs), len(s.SNISNIs))
	}
	for _, e := range s.SNIIPs {
		if e.IP == "203.0.113.50" || e.AutoAdded {
			t.Fatalf("reset kept auto-added IP: %+v", e)
		}
	}
	for _, e := range s.SNISNIs {
		if e.Host == "auto-added.example.com" || e.AutoAdded {
			t.Fatalf("reset kept auto-added SNI: %+v", e)
		}
	}
}

func TestSaveSettingsStaleSnapshotKeepsPrebuiltAutoAddedEntries(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seed := store.GetSettings()
	seed.SNIAutoScanOnConnect = true
	seed.SNIIPs = nil
	seed.SNISNIs = nil
	seed.SNISelectedIP = ""
	seed.SNISelectedSNI = ""
	if err := store.SaveSettings(seed); err != nil {
		t.Fatal(err)
	}
	stale := store.GetSettings() // snapshot loaded before the scanner appended

	if err := store.UpdateSNI(func(s *Settings) {
		s.SNIIPs = append(s.SNIIPs, SNIIP{
			IP: "127.0.0.1", Source: "auto-scan", Selected: selTrue(), AutoAdded: true,
			LastOK: true, LastMs: 15, LastAt: "then",
		})
		s.SNISNIs = append(s.SNISNIs, SNISNI{
			Host: "example.com", Source: "auto-scan", Selected: selTrue(), AutoAdded: true,
			LastOK: true, LastMs: 15, LastAt: "then",
		})
		s.SNISelectedIP = "127.0.0.1"
		s.SNISelectedSNI = "example.com"
	}); err != nil {
		t.Fatal(err)
	}
	live := store.GetSettings()
	if live.SNISelectionRev <= stale.SNISelectionRev {
		t.Fatalf("UpdateSNI auto-added revision = %d, want > %d", live.SNISelectionRev, stale.SNISelectionRev)
	}

	stale.Theme = "light"
	if err := store.SaveSettings(stale); err != nil {
		t.Fatal(err)
	}
	got := store.GetSettings()
	if got.Theme != "light" {
		t.Fatalf("Theme = %q, want saved light", got.Theme)
	}
	if len(got.SNIIPs) != 1 || !got.SNIIPs[0].AutoAdded || !got.SNIIPs[0].LastOK || got.SNIIPs[0].LastAt != "then" {
		t.Fatalf("stale save dropped/rewrote auto-added IP: %+v", got.SNIIPs)
	}
	if len(got.SNISNIs) != 1 || !got.SNISNIs[0].AutoAdded || !got.SNISNIs[0].LastOK || got.SNISNIs[0].LastAt != "then" {
		t.Fatalf("stale save dropped/rewrote auto-added SNI: %+v", got.SNISNIs)
	}
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("stale save clobbered pins: %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	if got.SNISelectionRev != live.SNISelectionRev {
		t.Fatalf("stale save rev = %d, want live %d", got.SNISelectionRev, live.SNISelectionRev)
	}

	// Even a stale snapshot that lists the same entry without the marker
	// keeps AutoAdded true, and an absent auto-added entry is restored.
	older := store.GetSettings()
	older.SNIIPs = []SNIIP{{IP: "127.0.0.1", LastOK: true}}
	older.SNISNIs = nil
	older.SNISelectionRev = stale.SNISelectionRev
	if err := store.SaveSettings(older); err != nil {
		t.Fatal(err)
	}
	got = store.GetSettings()
	if len(got.SNIIPs) != 1 || !got.SNIIPs[0].AutoAdded || len(got.SNISNIs) != 1 || !got.SNISNIs[0].AutoAdded {
		t.Fatalf("stale snapshot lost AutoAdded markers/entries: ips=%+v snis=%+v", got.SNIIPs, got.SNISNIs)
	}

	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewConfigStore(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	r := reloaded.GetSettings()
	if len(r.SNIIPs) != 1 || !r.SNIIPs[0].AutoAdded || len(r.SNISNIs) != 1 || !r.SNISNIs[0].AutoAdded {
		t.Fatalf("persisted auto-added markers = ip %+v sni %+v", r.SNIIPs, r.SNISNIs)
	}

	// An intentional tab edit bumps the revision and its entry set wins
	// (including removing auto-added entries).
	edit := store.GetSettings()
	edit.SNIIPs = nil
	edit.SNISNIs = nil
	edit.SNISelectedIP = ""
	edit.SNISelectedSNI = ""
	edit.SNISelectionRev++
	if err := store.SaveSettings(edit); err != nil {
		t.Fatal(err)
	}
	got = store.GetSettings()
	if len(got.SNIIPs) != 0 || len(got.SNISNIs) != 0 || got.SNISelectedIP != "" || got.SNISelectedSNI != "" {
		t.Fatalf("intentional tab edit did not win: ips=%+v snis=%+v pins=%q/%q",
			got.SNIIPs, got.SNISNIs, got.SNISelectedIP, got.SNISelectedSNI)
	}
}

func TestSNIPrebuiltFrontendWiring(t *testing.T) {
	backend := readLocalSrc(t, "types.go")
	if strings.Count(backend, "AutoAdded bool") < 2 || strings.Count(backend, `json:"autoAdded,omitempty"`) < 2 {
		t.Fatal("backend SNIIP/SNISNI missing AutoAdded marker field")
	}
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	if strings.Count(types, "autoAdded?: boolean") < 2 || strings.Count(types, "autoAdded: boolean") < 1 {
		t.Fatal("frontend SNIIP/SNISNI/SniListRow missing autoAdded mirror")
	}
	bindings := readLocalSrc(t, filepath.Join("frontend", "bindings", "nekogo", "models.ts"))
	if strings.Count(bindings, `"autoAdded"?: boolean`) < 2 {
		t.Fatal("generated Wails bindings missing autoAdded for SNIIP/SNISNI")
	}
	panel := readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue"))
	if strings.Count(panel, "autoAdded: !!e.autoAdded") < 2 {
		t.Fatal("SNI panel rows do not map autoAdded")
	}
	for _, want := range []string{"complete pre-built list", "yellow star"} {
		if !strings.Contains(panel, want) {
			t.Errorf("SNI panel copy missing %q", want)
		}
	}
	card := readFrontendSrc(t, filepath.Join("components", "SniListCard.vue"))
	for _, want := range []string{`v-if="r.autoAdded"`, `class="sni-auto-star"`, `Icon name="star"`, "Auto-added by the pre-built list scan"} {
		if !strings.Contains(card, want) {
			t.Errorf("SniListCard missing auto-added yellow-star marker %q", want)
		}
	}
	for _, want := range []string{`class="nb-act nb-act--sm sni-star"`, `class="sni-primary-badge"`} {
		if !strings.Contains(card, want) {
			t.Errorf("manual primary star / badge wiring missing %q", want)
		}
	}
	css := readFrontendSrc(t, filepath.Join("styles", "theme.css"))
	if !strings.Contains(css, ".sni-auto-star") || !strings.Contains(css, "color: var(--state-connecting)") {
		t.Fatal("theme.css missing distinct yellow .sni-auto-star style")
	}
	fa := readFrontendSrc(t, filepath.Join("locales", "fa.ts"))
	for _, want := range []string{
		`"Auto-added by the pre-built list scan"`,
		"فهرست کامل از پیش‌ساخته",
		"ستاره زرد",
		"When Auto-Scan is on and both lists are empty",
	} {
		if !strings.Contains(fa, want) {
			t.Errorf("Farsi locale missing pre-built auto-scan translation marker %q", want)
		}
	}
	settingsPanel := readFrontendSrc(t, filepath.Join("components", "SettingsPanel.vue"))
	if !strings.Contains(settingsPanel, "pre-built list") || !strings.Contains(settingsPanel, "yellow star") {
		t.Error("Settings auto-scan row does not describe the both-empty pre-built list flow")
	}
}
