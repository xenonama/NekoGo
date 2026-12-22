package main

// Cloudflare TLS scanner shared by Settings -> Tools, the WireGuard
// generator, SNI Spoofing and profile endpoint pickers.
//
// Unlike an ICMP ping or a bare TCP connect, every candidate is probed
// with a real TLS ClientHello/ServerHello handshake against the
// configured SNI (default www.cloudflare.com) on one of Cloudflare's
// standard HTTPS ports. Failures are discarded; passing results are
// ranked by handshake latency and persisted in Settings so every part
// of NekoGo can reuse the same data source.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Official Cloudflare IPv4/IPv6 ranges (cloudflare.com/ips).
var cloudflareIPv4Ranges = []string{
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
}

var cloudflareIPv6Ranges = []string{
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
}

// cloudflareAllowedPorts are the HTTPS ports Cloudflare serves.
var cloudflareAllowedPorts = []int{443, 2053, 2083, 2087, 2096, 8443}

const (
	cloudflareDefaultSNI             = "www.cloudflare.com"
	cloudflareDefaultTimeoutMs       = 2000
	cloudflareDefaultSamplesPerRange = 8
	cloudflareDefaultWorkers         = 32
	cloudflareMaxSamplesPerRange     = 256
)

// cloudflareScanState guards the single in-flight Cloudflare scan.
var cloudflareScanState = struct {
	mu        sync.Mutex
	running   bool
	cancel    context.CancelFunc
	done      int
	total     int
	last      string
	succeeded int
	failed    int
}{}

// cloudflareProbe performs one candidate handshake. Tests replace it to
// stay offline; production always does a real TLS handshake.
var cloudflareProbe = func(ctx context.Context, ip, sni string, port int, timeout time.Duration) SNIPairResult {
	return probeOnePairPort(ctx, ip, sni, port, timeout)
}

func isCloudflareAllowedPort(port int) bool {
	for _, p := range cloudflareAllowedPorts {
		if p == port {
			return true
		}
	}
	return false
}

// normalizeCloudflareScanRequest applies defaults and validates fields.
func normalizeCloudflareScanRequest(req CloudflareScanRequest) (CloudflareScanRequest, error) {
	req.SNI = strings.TrimSpace(req.SNI)
	if req.SNI == "" {
		req.SNI = cloudflareDefaultSNI
	}
	if strings.ContainsAny(req.SNI, "/ \t\r\n") {
		return req, fmt.Errorf("invalid SNI %q", req.SNI)
	}
	if len(req.Ports) == 0 {
		req.Ports = []int{443}
	}
	seen := map[int]bool{}
	ports := make([]int, 0, len(req.Ports))
	for _, p := range req.Ports {
		if !isCloudflareAllowedPort(p) {
			return req, fmt.Errorf("port %d is not a supported Cloudflare HTTPS port (use 443, 2053, 2083, 2087, 2096 or 8443)", p)
		}
		if !seen[p] {
			seen[p] = true
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)
	req.Ports = ports
	if req.TimeoutMs <= 0 {
		req.TimeoutMs = cloudflareDefaultTimeoutMs
	}
	if req.TimeoutMs < 100 {
		req.TimeoutMs = 100
	}
	if req.TimeoutMs > 30000 {
		req.TimeoutMs = 30000
	}
	if req.SamplesPerRange <= 0 {
		req.SamplesPerRange = cloudflareDefaultSamplesPerRange
	}
	if req.SamplesPerRange > cloudflareMaxSamplesPerRange {
		req.SamplesPerRange = cloudflareMaxSamplesPerRange
	}
	return req, nil
}

// cloudflareRangeSample returns count deterministic, distinct addresses
// spread across one prefix. The midpoint spacing depends only on the
// prefix and count, so the same request always scans the same addresses.
func cloudflareRangeSample(cidr string, count int) ([]string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil, fmt.Errorf("invalid Cloudflare range %q: %w", cidr, err)
	}
	if count <= 0 {
		return nil, nil
	}
	prefix = prefix.Masked()
	addr := prefix.Addr()
	is4 := addr.Is4()
	var raw []byte
	var totalBits int
	if is4 {
		a4 := addr.As4()
		raw = a4[:]
		totalBits = 32
	} else {
		a16 := addr.As16()
		raw = a16[:]
		totalBits = 128
	}
	hostBits := totalBits - prefix.Bits()
	if hostBits < 0 {
		return nil, fmt.Errorf("invalid prefix length for %q", cidr)
	}
	base := new(big.Int).SetBytes(raw)
	total := new(big.Int).Lsh(big.NewInt(1), uint(hostBits))
	// Skip the all-zero network address and, for IPv4, the broadcast
	// address when the prefix has room for it.
	start := big.NewInt(0)
	span := new(big.Int).Set(total)
	if hostBits >= 2 {
		start = big.NewInt(1)
		span.Sub(span, big.NewInt(2))
	} else if hostBits == 1 {
		span.Sub(span, big.NewInt(1))
	}
	if span.Sign() <= 0 {
		span = big.NewInt(1)
	}
	seen := make(map[string]bool, count)
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		// Midpoints of equal slices: (2i+1) * span / (2*count). This
		// spreads samples across the entire prefix, not just its head.
		num := new(big.Int).Mul(big.NewInt(int64(2*i+1)), span)
		off := new(big.Int).Quo(num, big.NewInt(int64(2*count)))
		val := new(big.Int).Add(base, start)
		val.Add(val, off)
		var b []byte
		if is4 {
			b = val.FillBytes(make([]byte, 4))
			out = append(out, netip.AddrFrom4([4]byte{b[0], b[1], b[2], b[3]}).String())
		} else {
			b = val.FillBytes(make([]byte, 16))
			var a [16]byte
			copy(a[:], b)
			out = append(out, netip.AddrFrom16(a).String())
		}
		key := out[len(out)-1]
		if seen[key] {
			// Extremely small prefixes can collapse midpoint rounding.
			// Nudge forward until unique within the span.
			for nudge := 1; nudge < count*4; nudge++ {
				v2 := new(big.Int).Add(val, big.NewInt(int64(nudge)))
				limit := new(big.Int).Add(base, total)
				if v2.Cmp(limit) >= 0 {
					break
				}
				var cand string
				if is4 {
					b := v2.FillBytes(make([]byte, 4))
					cand = netip.AddrFrom4([4]byte{b[0], b[1], b[2], b[3]}).String()
				} else {
					b := v2.FillBytes(make([]byte, 16))
					var a [16]byte
					copy(a[:], b)
					cand = netip.AddrFrom16(a).String()
				}
				if !seen[cand] {
					out[len(out)-1] = cand
					break
				}
			}
		}
		seen[out[len(out)-1]] = true
	}
	return out, nil
}

// cloudflareScanCandidates builds the deterministic candidate list over
// every enabled official range.
func cloudflareScanCandidates(req CloudflareScanRequest) ([]string, error) {
	ranges := make([]string, 0, len(cloudflareIPv4Ranges)+len(cloudflareIPv6Ranges))
	include4 := req.IncludeIPv4 == nil || *req.IncludeIPv4
	include6 := req.IncludeIPv6 == nil || *req.IncludeIPv6
	if include4 {
		ranges = append(ranges, cloudflareIPv4Ranges...)
	}
	if include6 {
		ranges = append(ranges, cloudflareIPv6Ranges...)
	}
	if len(ranges) == 0 {
		return nil, fmt.Errorf("enable at least one address family")
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range ranges {
		ips, err := cloudflareRangeSample(r, req.SamplesPerRange)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if seen[ip] {
				continue
			}
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out, nil
}

// ScanCloudflare runs one shared Cloudflare TLS scan. Every candidate is
// probed with a real TLS handshake on each requested port; only passing
// results are kept, ranked by latency ascending, and persisted into
// Settings.CloudflareScanResults. The scan is cancellable via
// CancelCloudflareScan and reports progress through CloudflareScanStatus.
func (a *App) ScanCloudflare(req CloudflareScanRequest) ([]CloudflareScanResult, error) {
	req, err := normalizeCloudflareScanRequest(req)
	if err != nil {
		return nil, err
	}
	ips, err := cloudflareScanCandidates(req)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 || len(req.Ports) == 0 {
		return nil, fmt.Errorf("nothing to scan")
	}
	cloudflareScanState.mu.Lock()
	if cloudflareScanState.running {
		cloudflareScanState.mu.Unlock()
		return nil, fmt.Errorf("Cloudflare scan already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	total := len(ips) * len(req.Ports)
	cloudflareScanState.running = true
	cloudflareScanState.cancel = cancel
	cloudflareScanState.done = 0
	cloudflareScanState.total = total
	cloudflareScanState.last = ""
	cloudflareScanState.succeeded = 0
	cloudflareScanState.failed = 0
	cloudflareScanState.mu.Unlock()
	defer func() {
		cloudflareScanState.mu.Lock()
		cloudflareScanState.running = false
		cloudflareScanState.cancel = nil
		cloudflareScanState.mu.Unlock()
	}()

	type job struct {
		ip   string
		port int
	}
	jobs := make(chan job)
	type outcome struct {
		res CloudflareScanResult
		ok  bool
	}
	results := make(chan outcome, total)
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	workers := cloudflareDefaultWorkers
	if total < workers {
		workers = total
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					results <- outcome{}
					continue
				}
				probe := cloudflareProbe(ctx, j.ip, req.SNI, j.port, timeout)
				out := outcome{ok: probe.OK}
				if probe.OK {
					family := "ipv4"
					if addr, err := netip.ParseAddr(j.ip); err == nil && addr.Is6() {
						family = "ipv6"
					}
					out.res = CloudflareScanResult{
						IP:          j.ip,
						SNI:         req.SNI,
						Port:        j.port,
						LatencyMs:   probe.LatencyMs,
						Family:      family,
						TLSVersion:  probe.TLSVersion,
						CertIssuer:  probe.CertIssuer,
						CertSubject: probe.CertSubject,
						ALPN:        probe.ALPN,
					}
				}
				results <- out
				cloudflareScanState.mu.Lock()
				cloudflareScanState.done++
				cloudflareScanState.last = net.JoinHostPort(j.ip, strconv.Itoa(j.port))
				if probe.OK {
					cloudflareScanState.succeeded++
				} else {
					cloudflareScanState.failed++
				}
				cloudflareScanState.mu.Unlock()
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, ip := range ips {
			for _, port := range req.Ports {
				select {
				case <-ctx.Done():
					return
				case jobs <- job{ip: ip, port: port}:
				}
			}
		}
	}()
	// Workers send a result for every job they pull (including skipped
	// jobs after cancellation), so result count always equals dispatched
	// jobs; buffer total prevents any send from blocking.
	go func() {
		wg.Wait()
		close(results)
	}()
	found := make([]CloudflareScanResult, 0)
	for out := range results {
		if out.ok {
			found = append(found, out.res)
		}
	}
	sortCloudflareResults(found)
	if err := a.store.UpdateCloudflareScanResults(func([]CloudflareScanResult) []CloudflareScanResult {
		return cloneSlice(found)
	}); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("Cloudflare scan: save results failed: %v", err))
	}
	if ctx.Err() != nil {
		return found, ctx.Err()
	}
	return found, nil
}

func sortCloudflareResults(results []CloudflareScanResult) {
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].LatencyMs != results[j].LatencyMs {
			return results[i].LatencyMs < results[j].LatencyMs
		}
		if results[i].IP != results[j].IP {
			return results[i].IP < results[j].IP
		}
		return results[i].Port < results[j].Port
	})
}

// CloudflareScanStatus reports the live progress of the shared scanner.
func (a *App) CloudflareScanStatus() (CloudflareScanStatus, error) {
	cloudflareScanState.mu.Lock()
	defer cloudflareScanState.mu.Unlock()
	return CloudflareScanStatus{
		Running:   cloudflareScanState.running,
		Done:      cloudflareScanState.done,
		Total:     cloudflareScanState.total,
		Last:      cloudflareScanState.last,
		Succeeded: cloudflareScanState.succeeded,
		Failed:    cloudflareScanState.failed,
	}, nil
}

// CancelCloudflareScan aborts the in-flight Cloudflare scan, if any.
func (a *App) CancelCloudflareScan() error {
	cloudflareScanState.mu.Lock()
	defer cloudflareScanState.mu.Unlock()
	if cloudflareScanState.cancel != nil {
		cloudflareScanState.cancel()
	}
	return nil
}

// GetCloudflareScanResults returns the persisted shared ranked results.
func (a *App) GetCloudflareScanResults() []CloudflareScanResult {
	out := cloneSlice(a.store.GetSettings().CloudflareScanResults)
	sortCloudflareResults(out)
	return out
}

// ClearCloudflareScanResults drops the persisted scanner results.
func (a *App) ClearCloudflareScanResults() error {
	return a.store.UpdateCloudflareScanResults(func([]CloudflareScanResult) []CloudflareScanResult {
		return nil
	})
}

// CloudflareScanExportJSON renders the given results (or the persisted
// list when nil/empty) as pretty JSON.
func (a *App) CloudflareScanExportJSON(results []CloudflareScanResult) (string, error) {
	if len(results) == 0 {
		results = a.GetCloudflareScanResults()
	}
	sortCloudflareResults(results)
	raw, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// CloudflareScanExportIPPort renders the given results (or the persisted
// list when nil/empty) as a newline-separated IP:port list. IPv6
// addresses are bracketed by net.JoinHostPort for copy/paste safety.
func (a *App) CloudflareScanExportIPPort(results []CloudflareScanResult) string {
	if len(results) == 0 {
		results = a.GetCloudflareScanResults()
	}
	sortCloudflareResults(results)
	var b strings.Builder
	for _, r := range results {
		if r.IP == "" || r.Port <= 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(net.JoinHostPort(strings.Trim(r.IP, "[]"), strconv.Itoa(r.Port)))
	}
	return b.String()
}

// ApplyCloudflareScanResult adds/selects a scanner result in the SNI
// Spoofing lists atomically (locked read-modify-write via UpdateSNI), so
// a concurrent settings save or scanner stamp cannot be clobbered. The
// result is also pinned as the primary IP/SNI pair.
func (a *App) ApplyCloudflareScanResult(req CloudflareApplyRequest) (Settings, error) {
	ip := strings.TrimSpace(req.IP)
	if ip == "" {
		return Settings{}, fmt.Errorf("ip is required")
	}
	if _, err := netip.ParseAddr(ip); err != nil {
		return Settings{}, fmt.Errorf("invalid ip %q", req.IP)
	}
	if req.Port != 0 && (req.Port < 1 || req.Port > 65535) {
		return Settings{}, fmt.Errorf("invalid port %d", req.Port)
	}
	current := a.store.GetSettings()
	var picked CloudflareScanResult
	found := false
	for _, r := range current.CloudflareScanResults {
		if r.IP != ip {
			continue
		}
		if req.Port != 0 && r.Port != req.Port {
			continue
		}
		if req.SNI != "" && r.SNI != req.SNI {
			continue
		}
		picked = r
		found = true
		break
	}
	if !found {
		// Allow applying a manually supplied endpoint too; stamps stay
		// empty except for the successful-selection marker.
		picked = CloudflareScanResult{IP: ip, Port: req.Port, SNI: strings.TrimSpace(req.SNI)}
	}
	sni := strings.TrimSpace(picked.SNI)
	if sni == "" {
		sni = strings.TrimSpace(req.SNI)
	}
	now := time.Now().Format(time.RFC3339)
	if err := a.store.UpdateSNI(func(s *Settings) {
		idx := -1
		for i := range s.SNIIPs {
			if s.SNIIPs[i].IP == ip {
				idx = i
				break
			}
		}
		selected := true
		if idx < 0 {
			s.SNIIPs = append(s.SNIIPs, SNIIP{IP: ip, Source: "cloudflare-scan", Selected: &selected})
			idx = len(s.SNIIPs) - 1
		}
		s.SNIIPs[idx].Selected = &selected
		if found {
			s.SNIIPs[idx].LastOK = true
			s.SNIIPs[idx].LastMs = picked.LatencyMs
			s.SNIIPs[idx].LastAt = now
			s.SNIIPs[idx].LastTLS = picked.TLSVersion
			s.SNIIPs[idx].LastIssuer = picked.CertIssuer
			s.SNIIPs[idx].LastSubject = picked.CertSubject
			s.SNIIPs[idx].LastALPN = picked.ALPN
			s.SNIIPs[idx].LastErrorKind = ""
		}
		if sni != "" {
			sidx := -1
			for i := range s.SNISNIs {
				if s.SNISNIs[i].Host == sni {
					sidx = i
					break
				}
			}
			if sidx < 0 {
				s.SNISNIs = append(s.SNISNIs, SNISNI{Host: sni, Source: "cloudflare-scan", Selected: &selected})
				sidx = len(s.SNISNIs) - 1
			}
			s.SNISNIs[sidx].Selected = &selected
			if found {
				s.SNISNIs[sidx].LastOK = true
				s.SNISNIs[sidx].LastMs = picked.LatencyMs
				s.SNISNIs[sidx].LastAt = now
				s.SNISNIs[sidx].LastTLS = picked.TLSVersion
				s.SNISNIs[sidx].LastIssuer = picked.CertIssuer
				s.SNISNIs[sidx].LastSubject = picked.CertSubject
				s.SNISNIs[sidx].LastALPN = picked.ALPN
				s.SNISNIs[sidx].LastErrorKind = ""
			}
			s.SNISelectedSNI = sni
		}
		s.SNISelectedIP = ip
	}); err != nil {
		return Settings{}, err
	}
	return a.store.GetSettings(), nil
}
