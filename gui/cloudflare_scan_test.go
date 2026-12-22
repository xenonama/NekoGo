package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCloudflareRangesAreComplete(t *testing.T) {
	if len(cloudflareIPv4Ranges) != 15 {
		t.Fatalf("IPv4 ranges = %d, want 15", len(cloudflareIPv4Ranges))
	}
	if len(cloudflareIPv6Ranges) != 7 {
		t.Fatalf("IPv6 ranges = %d, want 7", len(cloudflareIPv6Ranges))
	}
	for _, cidr := range append(append([]string{}, cloudflareIPv4Ranges...), cloudflareIPv6Ranges...) {
		if _, err := netip.ParsePrefix(cidr); err != nil {
			t.Errorf("official range %q invalid: %v", cidr, err)
		}
	}
	want := map[int]bool{443: true, 2053: true, 2083: true, 2087: true, 2096: true, 8443: true}
	if len(cloudflareAllowedPorts) != len(want) {
		t.Fatalf("allowed ports = %v", cloudflareAllowedPorts)
	}
	for _, p := range cloudflareAllowedPorts {
		if !want[p] {
			t.Errorf("unexpected allowed port %d", p)
		}
	}
}

func TestCloudflareRangeSampleDeterministicAndInRange(t *testing.T) {
	for _, cidr := range append(append([]string{}, cloudflareIPv4Ranges...), cloudflareIPv6Ranges...) {
		prefix := netip.MustParsePrefix(cidr)
		a, err := cloudflareRangeSample(cidr, 8)
		if err != nil {
			t.Fatalf("sample %s: %v", cidr, err)
		}
		b, err := cloudflareRangeSample(cidr, 8)
		if err != nil {
			t.Fatalf("sample %s (2): %v", cidr, err)
		}
		if len(a) != 8 {
			t.Fatalf("%s: got %d samples, want 8", cidr, len(a))
		}
		seen := map[string]bool{}
		for i, ip := range a {
			if ip != b[i] {
				t.Errorf("%s sample %d not deterministic: %s vs %s", cidr, i, ip, b[i])
			}
			addr, err := netip.ParseAddr(ip)
			if err != nil {
				t.Errorf("%s produced invalid IP %q", cidr, ip)
				continue
			}
			if !prefix.Contains(addr) {
				t.Errorf("%s produced %s outside the prefix", cidr, ip)
			}
			if addr.Is4() != prefix.Addr().Is4() {
				t.Errorf("%s family mismatch: %s", cidr, ip)
			}
			if seen[ip] {
				t.Errorf("%s duplicate sample %s", cidr, ip)
			}
			seen[ip] = true
		}
	}
}

func TestCloudflareCandidatesAllRanges(t *testing.T) {
	req, err := normalizeCloudflareScanRequest(CloudflareScanRequest{SamplesPerRange: 2})
	if err != nil {
		t.Fatal(err)
	}
	ips, err := cloudflareScanCandidates(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != (15+7)*2 {
		t.Fatalf("candidates = %d, want %d", len(ips), (15+7)*2)
	}
	f4, f6 := false, false
	for _, ip := range ips {
		addr := netip.MustParseAddr(ip)
		if addr.Is4() {
			f4 = true
		} else {
			f6 = true
		}
	}
	if !f4 || !f6 {
		t.Fatalf("candidates missing a family: v4=%v v6=%v", f4, f6)
	}
	no6 := false
	req4, err := normalizeCloudflareScanRequest(CloudflareScanRequest{
		SamplesPerRange: 2, IncludeIPv6: &no6,
	})
	if err != nil {
		t.Fatal(err)
	}
	ips4, err := cloudflareScanCandidates(req4)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips4) != 15*2 {
		t.Fatalf("IPv4-only candidates = %d, want %d", len(ips4), 30)
	}
	for _, ip := range ips4 {
		if netip.MustParseAddr(ip).Is6() {
			t.Fatalf("IPv6 candidate %s in IPv4-only scan", ip)
		}
	}
}

func TestCloudflareScanRequestValidation(t *testing.T) {
	if _, err := normalizeCloudflareScanRequest(CloudflareScanRequest{Ports: []int{80}}); err == nil {
		t.Fatal("port 80 accepted")
	}
	if _, err := normalizeCloudflareScanRequest(CloudflareScanRequest{SNI: "bad sni"}); err == nil {
		t.Fatal("SNI with space accepted")
	}
	req, err := normalizeCloudflareScanRequest(CloudflareScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if req.SNI != cloudflareDefaultSNI || len(req.Ports) != 1 || req.Ports[0] != 443 {
		t.Fatalf("defaults = %+v", req)
	}
	if req.TimeoutMs != cloudflareDefaultTimeoutMs || req.SamplesPerRange != cloudflareDefaultSamplesPerRange {
		t.Fatalf("numeric defaults = %+v", req)
	}
	req, err = normalizeCloudflareScanRequest(CloudflareScanRequest{Ports: []int{8443, 443, 8443, 2053}})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Ports) != 3 || req.Ports[0] != 443 || req.Ports[1] != 2053 || req.Ports[2] != 8443 {
		t.Fatalf("ports not deduped/sorted: %v", req.Ports)
	}
	if _, err := normalizeCloudflareScanRequest(CloudflareScanRequest{IncludeIPv4: boolPtr(false), IncludeIPv6: boolPtr(false)}); err != nil {
		// Family validation happens when candidates are built.
		t.Fatal(err)
	}
	no4, no6 := false, false
	if _, err := cloudflareScanCandidates(CloudflareScanRequest{IncludeIPv4: &no4, IncludeIPv6: &no6}); err == nil {
		t.Fatal("no address family accepted")
	}
}

// TestCloudflareResultsRankExportAndApply checks the shared persisted
// results are ranked, exportable as JSON and IP:port, and apply back to
// the SNI Spoofing lists atomically.
func TestCloudflareResultsRankExportAndApply(t *testing.T) {
	a := scanTestApp(t)
	if err := a.store.UpdateCloudflareScanResults(func([]CloudflareScanResult) []CloudflareScanResult {
		return []CloudflareScanResult{
			{IP: "173.245.48.16", SNI: "www.cloudflare.com", Port: 443, LatencyMs: 120, Family: "ipv4", TLSVersion: "1.3"},
			{IP: "2606:4700::10", SNI: "www.cloudflare.com", Port: 443, LatencyMs: 10, Family: "ipv6", TLSVersion: "1.3"},
			{IP: "173.245.48.17", SNI: "www.cloudflare.com", Port: 443, LatencyMs: 40, Family: "ipv4", TLSVersion: "1.3"},
		}
	}); err != nil {
		t.Fatal(err)
	}
	ranked := a.GetCloudflareScanResults()
	if len(ranked) != 3 || ranked[0].IP != "2606:4700::10" || ranked[1].IP != "173.245.48.17" || ranked[2].IP != "173.245.48.16" {
		t.Fatalf("ranked order wrong: %+v", ranked)
	}
	js, err := a.CloudflareScanExportJSON(ranked)
	if err != nil {
		t.Fatalf("ExportJSON: %v", err)
	}
	var decoded []CloudflareScanResult
	if err := json.Unmarshal([]byte(js), &decoded); err != nil {
		t.Fatalf("export JSON invalid: %v", err)
	}
	if len(decoded) != 3 || decoded[0].IP != "2606:4700::10" {
		t.Fatalf("export JSON wrong: %s", js)
	}
	lines := a.CloudflareScanExportIPPort(ranked)
	wantLines := "[2606:4700::10]:443\n173.245.48.17:443\n173.245.48.16:443"
	if lines != wantLines {
		t.Fatalf("IP:port export = %q, want %q", lines, wantLines)
	}

	settings, err := a.ApplyCloudflareScanResult(CloudflareApplyRequest{IP: "173.245.48.17", Port: 443, SNI: "www.cloudflare.com"})
	if err != nil {
		t.Fatalf("ApplyCloudflareScanResult: %v", err)
	}
	if settings.SNISelectedIP != "173.245.48.17" || settings.SNISelectedSNI != "www.cloudflare.com" {
		t.Fatalf("selection not pinned: ip=%q sni=%q", settings.SNISelectedIP, settings.SNISelectedSNI)
	}
	var foundIP, foundSNI bool
	for _, e := range settings.SNIIPs {
		if e.IP == "173.245.48.17" {
			foundIP = true
			if e.Selected == nil || !*e.Selected || !e.LastOK || e.LastMs != 40 || e.LastAt == "" {
				t.Errorf("applied IP row not stamped/selected: %+v", e)
			}
		}
	}
	for _, e := range settings.SNISNIs {
		if e.Host == "www.cloudflare.com" {
			foundSNI = true
			if e.Selected == nil || !*e.Selected || !e.LastOK {
				t.Errorf("applied SNI row not stamped/selected: %+v", e)
			}
		}
	}
	if !foundIP || !foundSNI {
		t.Fatalf("applied result not present in lists: ips=%+v snis=%+v", settings.SNIIPs, settings.SNISNIs)
	}
	if _, err := a.ApplyCloudflareScanResult(CloudflareApplyRequest{IP: "not-an-ip"}); err == nil {
		t.Fatal("invalid IP accepted by ApplyCloudflareScanResult")
	}
	if err := a.ClearCloudflareScanResults(); err != nil {
		t.Fatal(err)
	}
	if len(a.GetCloudflareScanResults()) != 0 {
		t.Fatal("ClearCloudflareScanResults left results behind")
	}
}

// TestScanCloudflarePersistsPassingResults runs the real worker pool with
// a synthetic probe (no internet): only passing results are kept, ranked
// by latency, persisted in Settings, and progress counters are exact.
func TestScanCloudflarePersistsPassingResults(t *testing.T) {
	oldProbe := cloudflareProbe
	t.Cleanup(func() { cloudflareProbe = oldProbe })

	no6 := false
	req, err := normalizeCloudflareScanRequest(CloudflareScanRequest{SamplesPerRange: 1, IncludeIPv6: &no6})
	if err != nil {
		t.Fatal(err)
	}
	ips, err := cloudflareScanCandidates(req)
	if err != nil || len(ips) == 0 {
		t.Fatalf("candidates: %v %v", ips, err)
	}
	slow, fast := ips[0], ips[1]
	cloudflareProbe = func(ctx context.Context, ip, sni string, port int, timeout time.Duration) SNIPairResult {
		if port != 443 {
			return SNIPairResult{IP: ip, SNI: sni, Error: "refused", ErrorKind: "refused"}
		}
		switch ip {
		case slow:
			return SNIPairResult{IP: ip, SNI: sni, OK: true, LatencyMs: 90, TLSVersion: "1.3"}
		case fast:
			return SNIPairResult{IP: ip, SNI: sni, OK: true, LatencyMs: 20, TLSVersion: "1.3"}
		}
		return SNIPairResult{IP: ip, SNI: sni, Error: "refused", ErrorKind: "refused"}
	}
	a := scanTestApp(t)
	res, err := a.ScanCloudflare(CloudflareScanRequest{SamplesPerRange: 1, IncludeIPv6: &no6, TimeoutMs: 150})
	if err != nil {
		t.Fatalf("ScanCloudflare: %v", err)
	}
	if len(res) != 2 || res[0].IP != fast || res[1].IP != slow {
		t.Fatalf("ranked results = %+v, want fast then slow", res)
	}
	if res[0].Port != 443 || res[0].SNI != cloudflareDefaultSNI || res[0].LatencyMs != 20 || res[0].TLSVersion != "1.3" || res[0].Family != "ipv4" {
		t.Fatalf("result fields wrong: %+v", res[0])
	}
	persisted := a.GetCloudflareScanResults()
	if len(persisted) != 2 || persisted[0].IP != fast {
		t.Fatalf("persisted = %+v", persisted)
	}
	st, err := a.CloudflareScanStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.Running {
		t.Fatal("scanner still running after return")
	}
	if st.Total != len(ips) || st.Done != len(ips) || st.Succeeded != 2 || st.Failed != len(ips)-2 {
		t.Fatalf("status = %+v (total candidates %d)", st, len(ips))
	}
}

func TestProbeOnePairPortIPv6Bracketed(t *testing.T) {
	// [::1]:1 is a bracketed IPv6 literal; without JoinHostPort the dial
	// fails with "too many colons". Connection refused (or timeout) is the
	// expected network result instead.
	res := probeOnePairPort(context.Background(), "::1", "example.com", 1, 2*time.Second)
	if res.OK {
		t.Fatalf("unexpected success dialing [::1]:1: %+v", res)
	}
	if strings.Contains(res.Error, "too many colons") {
		t.Fatalf("IPv6 host not bracket-joined: %s", res.Error)
	}
}

func TestCloudflareScanCancelIdle(t *testing.T) {
	a := scanTestApp(t)
	if err := a.CancelCloudflareScan(); err != nil {
		t.Fatalf("CancelCloudflareScan idle: %v", err)
	}
}

func TestCloudflareScanCancelsInFlight(t *testing.T) {
	oldProbe := cloudflareProbe
	t.Cleanup(func() { cloudflareProbe = oldProbe })

	var once sync.Once
	started := make(chan struct{})
	cloudflareProbe = func(ctx context.Context, ip, sni string, port int, timeout time.Duration) SNIPairResult {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return SNIPairResult{IP: ip, SNI: sni, Error: ctx.Err().Error(), ErrorKind: "timeout"}
	}
	a := scanTestApp(t)
	type result struct {
		rows []CloudflareScanResult
		err  error
	}
	done := make(chan result, 1)
	go func() {
		no6 := false
		rows, err := a.ScanCloudflare(CloudflareScanRequest{
			SamplesPerRange: 2, IncludeIPv6: &no6, TimeoutMs: 1000,
		})
		done <- result{rows, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("scan never probed a candidate")
	}
	if st, _ := a.CloudflareScanStatus(); !st.Running {
		t.Fatal("status.running is false while scan is in flight")
	}
	if err := a.CancelCloudflareScan(); err != nil {
		t.Fatalf("CancelCloudflareScan: %v", err)
	}
	select {
	case out := <-done:
		if !errors.Is(out.err, context.Canceled) {
			t.Fatalf("cancelled scan error = %v, want context.Canceled", out.err)
		}
		if len(out.rows) != 0 {
			t.Fatalf("cancelled scan returned rows: %+v", out.rows)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scan did not stop after CancelCloudflareScan")
	}
	st, err := a.CloudflareScanStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.Running {
		t.Fatal("scanner still running after cancel returned")
	}
	if st.Done > st.Total {
		t.Fatalf("progress overshot: %+v", st)
	}
}
