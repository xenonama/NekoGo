package main

// sni_scan.go — on-demand (IP, SNI) health scanner for the SNI tab,
// plus the shared probe/state plumbing used by the optional connect-time
// scanner in sni_autoscan.go.
//
// There is deliberately no automatic discovery or background scan:
// the manual scanner runs only when the user presses "Scan all", and
// the connect-time scan runs only when Settings.SNIAutoScanOnConnect is
// explicitly enabled (bug B7 was an undisablable auto-scan). Results
// persist into the curated settings.SNIIPs / settings.SNISNIs entries
// (LastOK/LastMs/LastAt/LastTLS). The manual/checked scanners NEVER add
// or remove entries (bug B6 was a scan that dropped its results on the
// floor; the mirror bug — inventing entries — is refused here too). Only
// the both-lists-empty Auto-Scan pre-built flow appends passing entries
// marked AutoAdded (sni_autoscan_prebuilt.go).

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SNIPairResult is one (IP, SNI) TLS probe outcome. The inspector fields
// (certificate issuer/subject, ALPN, error class) describe the same
// handshake the OK/latency verdict comes from.
type SNIPairResult struct {
	IP          string `json:"ip"`
	SNI         string `json:"sni"`
	OK          bool   `json:"ok"`
	LatencyMs   int    `json:"latencyMs"`
	TLSVersion  string `json:"tlsVersion,omitempty"`
	CertIssuer  string `json:"certIssuer,omitempty"`
	CertSubject string `json:"certSubject,omitempty"`
	ALPN        string `json:"alpn,omitempty"`
	ErrorKind   string `json:"errorKind,omitempty"`
	Error       string `json:"error,omitempty"`
}

// SNIScanStatus is the live scanner state polled by the SNI tab.
type SNIScanStatus struct {
	Running bool   `json:"running"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Last    string `json:"last,omitempty"`
}

// sniScanState guards the one in-flight scan (a second ScanSNIPairs
// while one runs fails fast instead of piling up). running stays true
// until the scan's own cleanup: a cancel only asks the workers to stop,
// and they keep draining for as long as their handshakes take, so keying
// the guard (and the UI's progress readout) on cancel would let a second
// scan start on top of the first and double-count done/total.
var sniScanState = struct {
	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    int
	total   int
	last    string
}{}

// sniScanPortOverride is a test hook: 0 means the production CF
// HTTPS port 443; tests point it at a local httptest TLS listener.
var sniScanPortOverride int

// sniScanTestRootCAs is a test hook returning extra TLS roots: nil
// in production (system roots only); the local-TLS test supplies its
// httptest server's cert pool. Chain validation is ALWAYS on — there
// is no insecure skip.
var sniScanTestRootCAs = func() *x509.CertPool { return nil }

// scanPairPort resolves the probe port (production 443).
func scanPairPort() int {
	if sniScanPortOverride != 0 {
		return sniScanPortOverride
	}
	return 443
}

// probeOnePair runs one real TLS handshake against ip:port with
// ServerName sni and full certificate-chain validation. The TLS
// version, certificate names, ALPN and failure class reported come
// from the negotiated connection state / handshake error.
func probeOnePair(ctx context.Context, ip, sni string) SNIPairResult {
	return probeOnePairTimeout(ctx, ip, sni, 8*time.Second)
}

// probeOnePairTimeout is probeOnePair with an explicit dial+handshake
// budget. The connect-time auto scanner passes a shorter budget so a
// handful of filtered/hanging edges cannot tie up the worker pool for
// the whole scan window.
func probeOnePairTimeout(ctx context.Context, ip, sni string, timeout time.Duration) SNIPairResult {
	return probeOnePairPort(ctx, ip, sni, scanPairPort(), timeout)
}

// probeOnePairPort is the explicit-port form of probeOnePairTimeout used by
// the Cloudflare TLS scanner and the WireGuard generator's endpoint picker.
// The endpoint is joined with net.JoinHostPort so IPv6 literals are
// bracketed instead of producing "2001:db8::1:443".
func probeOnePairPort(ctx context.Context, ip, sni string, port int, timeout time.Duration) SNIPairResult {
	res := SNIPairResult{IP: ip, SNI: sni}
	if port <= 0 {
		port = scanPairPort()
	}
	// Test hook: sniScanPortOverride redirects probes to a local TLS
	// listener. Production keeps 0 and dials the requested port.
	if sniScanPortOverride != 0 {
		port = sniScanPortOverride
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	start := time.Now()
	elapsed := func() int {
		ms := int(time.Since(start).Milliseconds())
		if ms < 1 {
			ms = 1
		}
		return ms
	}
	pairCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dialer := &net.Dialer{}
	raw, err := dialer.DialContext(pairCtx, "tcp", net.JoinHostPort(ip, strconv.Itoa(port)))
	if err != nil {
		res.LatencyMs = elapsed()
		res.Error = err.Error()
		res.ErrorKind = classifyTLSError(err)
		return res
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(timeout))
	tlsCfg := &tls.Config{
		ServerName: sni,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
	}
	if pool := sniScanTestRootCAs(); pool != nil {
		tlsCfg.RootCAs = pool
	}
	// A normal, complete TLS handshake. The engine's decoy-ClientHello
	// injection happens on its WinDivert data path; a lone split hello
	// without that decoy is reset by DPI on common filtered networks, so
	// probing with it reported every working edge as dead.
	conn := tls.Client(raw, tlsCfg)
	if err := conn.HandshakeContext(pairCtx); err != nil {
		res.LatencyMs = elapsed()
		res.Error = err.Error()
		res.ErrorKind = classifyTLSError(err)
		return res
	}
	_ = conn.Close()
	state := conn.ConnectionState()
	res.OK = true
	res.LatencyMs = elapsed()
	res.ALPN = state.NegotiatedProtocol
	if state.Version != 0 {
		res.TLSVersion = tlsVersionName(state.Version)
	}
	if len(state.PeerCertificates) > 0 {
		cert := state.PeerCertificates[0]
		res.CertIssuer = cert.Issuer.String()
		res.CertSubject = cert.Subject.String()
	}
	return res
}

func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "1.3"
	case tls.VersionTLS12:
		return "1.2"
	default:
		return fmt.Sprintf("0x%04x", v)
	}
}

// classifyTLSError maps a handshake failure to the actionable classes
// the SNI tab inspector shows: timeout, reset (RST/EOF/DPI close),
// record-header (not a TLS listener), cert (chain/name mismatch),
// alert (TLS-level rejection), refused, and network.
func classifyTLSError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	var rhe tls.RecordHeaderError
	if errors.As(err, &rhe) {
		return "record-header"
	}
	var alert tls.AlertError
	if errors.As(err, &alert) {
		return "alert"
	}
	var unknownCA x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	var constraintErr x509.ConstraintViolationError
	if errors.As(err, &unknownCA) || errors.As(err, &hostErr) ||
		errors.As(err, &certInvalid) || errors.As(err, &constraintErr) {
		return "cert"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "reset"
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "certificate") || strings.Contains(low, "x509"):
		return "cert"
	case strings.Contains(low, "first record does not look like tls") ||
		strings.Contains(low, "record header") || strings.Contains(low, "oversized record"):
		return "record-header"
	case strings.Contains(low, "remote error") || strings.Contains(low, "alert"):
		return "alert"
	case strings.Contains(low, "reset") || strings.Contains(low, "forcibly closed") ||
		strings.Contains(low, "broken pipe") || strings.Contains(low, "wsarecv") ||
		strings.Contains(low, "unexpected eof"):
		return "reset"
	case strings.Contains(low, "refused"):
		return "refused"
	case strings.Contains(low, "no such host") || strings.Contains(low, "dns"):
		return "dns"
	}
	return "network"
}

// ScanSNIPairs probes every (ip, sni) combination with real TLS
// handshakes (bounded concurrency 8), then persists each outcome
// into the matching settings.SNIIPs / settings.SNISNIs entries.
// Unknown ips/snis (not in the curated lists) are still probed and
// returned — they just have nowhere to persist to.
func (a *App) ScanSNIPairs(ips []string, snis []string) ([]SNIPairResult, error) {
	if len(ips) == 0 || len(snis) == 0 {
		return nil, fmt.Errorf("nothing to scan: need at least one IP and one SNI")
	}
	sniScanState.mu.Lock()
	if sniScanState.running {
		sniScanState.mu.Unlock()
		return nil, fmt.Errorf("scan already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	sniScanState.running = true
	sniScanState.cancel = cancel
	sniScanState.done = 0
	total := len(ips) * len(snis)
	sniScanState.total = total
	sniScanState.mu.Unlock()
	defer func() {
		sniScanState.mu.Lock()
		sniScanState.running = false
		sniScanState.cancel = nil
		sniScanState.mu.Unlock()
	}()

	type job struct{ ip, sni string }
	jobs := make(chan job)
	results := make(chan SNIPairResult, total)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				r := probeOnePair(ctx, j.ip, j.sni)
				results <- r
				sniScanState.mu.Lock()
				sniScanState.done++
				sniScanState.last = j.ip + " / " + j.sni
				sniScanState.mu.Unlock()
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, ip := range ips {
			for _, sni := range snis {
				select {
				case <-ctx.Done():
					return
				case jobs <- job{ip, sni}:
				}
			}
		}
	}()
	wg.Wait()
	close(results)
	out := make([]SNIPairResult, 0, total)
	byIP := map[string]SNIPairResult{}
	bySNI := map[string]SNIPairResult{}
	for r := range results {
		out = append(out, r)
		// Best result per endpoint/SNI, not last-write-wins: workers finish
		// in any order, so a failing pair could overwrite a passing one for
		// the same IP and the stamped verdict became random.
		keepBestSNIResult(byIP, r.IP, r)
		keepBestSNIResult(bySNI, r.SNI, r)
	}
	// Persist into the curated lists. The manual/checked scanner stamps
	// only the existing rows; the both-lists-empty Auto-Scan pre-built
	// flow appends passing entries (sni_autoscan_prebuilt.go).
	now := time.Now().Format(time.RFC3339)
	if err := a.store.UpdateSNI(func(s *Settings) {
		for i := range s.SNIIPs {
			if r, ok := byIP[s.SNIIPs[i].IP]; ok {
				s.SNIIPs[i].LastOK = r.OK
				s.SNIIPs[i].LastMs = r.LatencyMs
				s.SNIIPs[i].LastAt = now
				s.SNIIPs[i].LastTLS = r.TLSVersion
				s.SNIIPs[i].LastIssuer = r.CertIssuer
				s.SNIIPs[i].LastSubject = r.CertSubject
				s.SNIIPs[i].LastALPN = r.ALPN
				s.SNIIPs[i].LastErrorKind = r.ErrorKind
			}
		}
		for i := range s.SNISNIs {
			if r, ok := bySNI[s.SNISNIs[i].Host]; ok {
				s.SNISNIs[i].LastOK = r.OK
				s.SNISNIs[i].LastMs = r.LatencyMs
				s.SNISNIs[i].LastAt = now
				s.SNISNIs[i].LastTLS = r.TLSVersion
				s.SNISNIs[i].LastIssuer = r.CertIssuer
				s.SNISNIs[i].LastSubject = r.CertSubject
				s.SNISNIs[i].LastALPN = r.ALPN
				s.SNISNIs[i].LastErrorKind = r.ErrorKind
			}
		}
	}); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("SNI scan: save results failed: %v", err))
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	return out, nil
}

// keepBestSNIResult stores the best result for one endpoint/SNI: any
// success beats a failure, and among equals the lowest positive latency
// wins.
func keepBestSNIResult(m map[string]SNIPairResult, key string, r SNIPairResult) {
	prev, ok := m[key]
	if !ok {
		m[key] = r
		return
	}
	if r.OK != prev.OK {
		if r.OK {
			m[key] = r
		}
		return
	}
	if r.LatencyMs > 0 && (prev.LatencyMs <= 0 || r.LatencyMs < prev.LatencyMs) {
		m[key] = r
	}
}

// ScanSNIStatus reports the live scanner progress for the SNI tab.
func (a *App) ScanSNIStatus() (SNIScanStatus, error) {
	sniScanState.mu.Lock()
	defer sniScanState.mu.Unlock()
	return SNIScanStatus{
		Running: sniScanState.running,
		Done:    sniScanState.done,
		Total:   sniScanState.total,
		Last:    sniScanState.last,
	}, nil
}

// CancelSNIScan aborts the in-flight scan, if any. Reports whether
// anything was actually cancelled.
func (a *App) CancelSNIScan() error {
	sniScanState.mu.Lock()
	defer sniScanState.mu.Unlock()
	if sniScanState.cancel == nil {
		return nil
	}
	// Signal only: running/cancel stay set until the scan's own deferred
	// cleanup, so the UI keeps reporting the drain and a second scan
	// cannot start while the first one's workers are still in flight.
	sniScanState.cancel()
	return nil
}

// --- ClientHello splitting helpers ------------------------------------------
//
// These mirror core/src/fake_tcp.rs (MIN_SPLIT_LABEL, MAX_HELLO_CUTS) so the
// split shape follows the engine's hello_split strategy. They are kept as
// standalone helpers for the engine-shape tests; probing itself now uses a
// plain TLS handshake (see probeOnePair).
const (
	minSplitLabel = 5
	maxHelloCuts  = 3
)

// splitHelloConn cuts the first ClientHello record into several TCP writes.
// Go's net.Conn already sets TCP_NODELAY, so each Write is its own segment
// and the server's stack reassembles the identical byte stream. Every other
// write — and every write after the hello — passes through untouched.
//
// Only a COPY of the hello is kept: crypto/tls hands Write its own reusable
// buffer, so retaining the pieces (which are views into it) would leave this
// struct holding bytes that change under it once the next record is written.
type splitHelloConn struct {
	net.Conn
	hello []byte
}

func (c *splitHelloConn) Write(b []byte) (int, error) {
	if c.hello == nil && isTLSClientHello(b) {
		c.hello = append([]byte(nil), b...)
		for _, p := range splitClientHello(b) {
			if _, err := c.Conn.Write(p); err != nil {
				return 0, err
			}
		}
		return len(b), nil
	}
	return c.Conn.Write(b)
}

// isTLSClientHello reports whether b is a handshake record carrying a
// ClientHello: content type 0x16, handshake type 0x01 at offset 5.
func isTLSClientHello(b []byte) bool {
	return len(b) > 6 && b[0] == 0x16 && b[1] == 0x03 && b[5] == 0x01
}

// sniHostSpan locates the hostname inside a ClientHello and returns its
// offset and length. Same walk as the engine's: extension type 0x0000, two
// length fields, a name-type byte, then the name.
func sniHostSpan(h []byte) (off, length int, ok bool) {
	if len(h) < 50 || h[0] != 0x16 {
		return 0, 0, false
	}
	end := len(h) - 10
	for i := 5; i < end && i+9 < len(h); i++ {
		if h[i] != 0 || h[i+1] != 0 {
			continue
		}
		extLen := int(h[i+2])<<8 | int(h[i+3])
		if extLen < 7 || extLen > 260 || i+4+extLen > len(h) {
			continue
		}
		if lstLen := int(h[i+4])<<8 | int(h[i+5]); lstLen != extLen-2 {
			continue
		}
		if h[i+6] != 0 {
			continue
		}
		nameLen := int(h[i+7])<<8 | int(h[i+8])
		if nameLen < 1 || nameLen > 253 || nameLen != extLen-5 {
			continue
		}
		return i + 9, nameLen, true
	}
	return 0, 0, false
}

// splitClientHello cuts h into contiguous pieces so that no piece holds a
// whole hostname label long enough to be a blocklist key. The cut is the
// label midpoint, not a random offset: this is a measurement tool, and a
// stable shape makes two scans of the same endpoint comparable. Lossless
// and in order. Returns h as a single piece when there is nothing to hide.
func splitClientHello(h []byte) [][]byte {
	off, n, ok := sniHostSpan(h)
	if !ok {
		return [][]byte{h}
	}
	host := h[off : off+n]
	type label struct{ at, size int }
	var labels []label
	for i := 0; i < len(host); {
		j := i
		for j < len(host) && host[j] != '.' {
			j++
		}
		if j-i >= minSplitLabel {
			labels = append(labels, label{off + i, j - i})
		}
		i = j + 1
	}
	sort.Slice(labels, func(a, b int) bool {
		if labels[a].size != labels[b].size {
			return labels[a].size > labels[b].size
		}
		return labels[a].at < labels[b].at
	})
	if len(labels) > maxHelloCuts {
		labels = labels[:maxHelloCuts]
	}
	var cuts []int
	for _, l := range labels {
		cuts = append(cuts, l.at+l.size/2)
	}
	sort.Ints(cuts)
	out := make([][]byte, 0, len(cuts)+1)
	prev := 0
	for _, c := range cuts {
		if c <= prev || c >= len(h) {
			continue
		}
		out = append(out, h[prev:c])
		prev = c
	}
	out = append(out, h[prev:])
	if len(out) < 2 {
		return [][]byte{h}
	}
	return out
}
