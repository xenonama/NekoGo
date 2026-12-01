package main

// Regression tests for pinging CoreSpoof profiles (Proxies Test / Test
// All) and for the engine-readiness contract SpoofManager.Start now
// enforces.
//
// The chain under test is fully local (no admin rights, no WinDivert):
//
//	probe client -> ephemeral sing-box mixed inbound -> trojan
//	outbound -> spoof front rewrite -> relay mock ("sni-spoof.exe")
//	-> trojan-over-TLS stand-in -> httptest origin
//
// The relay mock's SPOOFRELAY_DELAY_MS reproduces the real engine's
// asynchronous startup: engine.rs opens its WinDivert handles and
// binds LISTEN_PORT only after process spawn, and prints
// "[INFO] engine RUNNING" after that. Before Start waited for that
// readiness line, the probe raced the bind and its first dial failed
// with a refused connection / "forcibly closed" — the exact error the
// Proxies rows showed for every spoof config.

import (
	"bufio"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// buildSpoofRelayMock compiles testdata/spoofrelaymock and points the
// SpoofManager exe overrides at it (same pattern as buildSpoofMock).
func buildSpoofRelayMock(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	name := "spoofrelaymock"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	mock := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-o", mock, "./testdata/spoofrelaymock")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build spoofrelaymock: %v\n%s", err, out)
	}
	oldExe, oldDir := spoofExeOverride, spoofExeDirOverride
	spoofExeOverride = mock
	spoofExeDirOverride = dir
	t.Cleanup(func() {
		spoofExeOverride, spoofExeDirOverride = oldExe, oldDir
		clearSpoofFrontPort()
	})
}

// TestSpoofManagerStartWaitsForEngineReady: with a delayed listener
// (the real engine's WinDivert-open window), Start must not return
// until the engine's own readiness line lands, and a dial right after
// Start must succeed. That is the contract Connect and the latency
// probe rely on.
func TestSpoofManagerStartWaitsForEngineReady(t *testing.T) {
	t.Setenv("SPOOFRELAY_DELAY_MS", "900")
	buildSpoofRelayMock(t)
	m := NewSpoofManager(make(chan LogEntry, 256))
	start := time.Now()
	if err := m.Start(spoofTestProfile(), spoofTestSettings()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	if elapsed := time.Since(start); elapsed < 800*time.Millisecond {
		t.Fatalf("Start returned after %v, want >= ~900ms (engine not ready yet)", elapsed)
	}
	port := m.GetListenPort()
	if port <= 0 {
		t.Fatalf("GetListenPort = %d after Start", port)
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("dial engine port right after Start: %v", err)
	}
	c.Close()
}

// TestSpoofManagerStartReportsDeadEngine: the engine process dying
// before its readiness line must fail Start with the engine's own
// [ERROR] text, not a silent success. The relay mock exits when the
// delay is negative (test hook: "-1" = die during startup).
func TestSpoofManagerStartReportsDeadEngine(t *testing.T) {
	t.Setenv("SPOOFRELAY_DELAY_MS", "-1")
	buildSpoofRelayMock(t)
	m := NewSpoofManager(make(chan LogEntry, 256))
	err := m.Start(spoofTestProfile(), spoofTestSettings())
	if err == nil {
		_ = m.Stop()
		t.Fatal("Start succeeded although the engine died during startup")
	}
	if !strings.Contains(err.Error(), "mock engine cannot start") {
		t.Fatalf("Start error = %q, want the engine's own [ERROR] text in it", err)
	}
	if m.IsRunning() {
		t.Fatalf("IsRunning = true after failed Start; want false")
	}
}

// startTrojanTLSServer runs a minimal single-password trojan server:
// TLS accept, SHA224(password) hex check, SOCKS-style destination
// parse, then a raw relay to the requested target. The certificate is
// borrowed from a throwaway httptest TLS server; the probe profile
// sets AllowInsecure, so chain validation is skipped on the client.
func startTrojanTLSServer(t *testing.T, password string) (port int) {
	t.Helper()
	certSrv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certSrv.Close)
	cert := certSrv.TLS.Certificates[0]

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen trojan: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveTrojanConn(conn, cert, password)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func serveTrojanConn(conn net.Conn, cert tls.Certificate, password string) {
	defer conn.Close()
	tconn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
	if err := tconn.Handshake(); err != nil {
		return
	}
	serveTrojanStream(tconn, password)
}

// startTrojanWSTLSServer is startTrojanTLSServer with the transport a
// real spoof profile carries: TLS, then the sing-box ws transport's
// HTTP Upgrade and masked binary frames, then the same trojan stream.
// Rescue candidates must be tls+ws to be engine-eligible
// (spoofEligibilityIssue), so the rescue probes need this layer.
func startTrojanWSTLSServer(t *testing.T, password string) (port int) {
	t.Helper()
	certSrv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certSrv.Close)
	cert := certSrv.TLS.Certificates[0]

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ws trojan: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tconn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tconn.Handshake(); err != nil {
					return
				}
				ws, err := acceptWebSocket(tconn)
				if err != nil {
					return
				}
				serveTrojanStream(ws, password)
			}(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// acceptWebSocket completes the server side of the sing-box ws
// transport's upgrade. The returned conn reads masked client frames and
// writes unmasked binary frames.
func acceptWebSocket(conn net.Conn) (net.Conn, error) {
	br := bufio.NewReader(conn)
	var key string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "Sec-WebSocket-Key") {
			key = strings.TrimSpace(value)
		}
	}
	if key == "" {
		return nil, fmt.Errorf("ws upgrade without Sec-WebSocket-Key")
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n"
	if _, err := io.WriteString(conn, resp); err != nil {
		return nil, err
	}
	return &wsConn{conn: conn, br: br}, nil
}

type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
	buf  []byte
}

func (c *wsConn) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		opcode, payload, err := c.readFrame()
		if err != nil {
			return 0, err
		}
		switch opcode {
		case 0x8: // close
			return 0, io.EOF
		case 0x9: // ping
			if err := c.writeFrame(0xA, payload); err != nil {
				return 0, err
			}
		case 0xA: // pong
		default: // text/binary/continuation
			c.buf = payload
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *wsConn) readFrame() (byte, []byte, error) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c.br, hdr); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	n := int(hdr[1] & 0x7f)
	switch n {
	case 126:
		ext := make([]byte, 2)
		if _, err := io.ReadFull(c.br, ext); err != nil {
			return 0, nil, err
		}
		n = int(binary.BigEndian.Uint16(ext))
	case 127:
		ext := make([]byte, 8)
		if _, err := io.ReadFull(c.br, ext); err != nil {
			return 0, nil, err
		}
		n = int(binary.BigEndian.Uint64(ext))
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	hdr := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		hdr = append(hdr, byte(len(payload)))
	case len(payload) <= 65535:
		hdr = append(hdr, 126, byte(len(payload)>>8), byte(len(payload)))
	default:
		hdr = append(hdr, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(len(payload)))
		hdr = append(hdr, ext[:]...)
	}
	if _, err := c.conn.Write(append(hdr, payload...)); err != nil {
		return err
	}
	return nil
}

func (c *wsConn) Write(p []byte) (int, error) {
	if err := c.writeFrame(0x2, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *wsConn) Close() error                       { return c.conn.Close() }
func (c *wsConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *wsConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *wsConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *wsConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

func serveTrojanStream(tconn net.Conn, password string) {
	sum := sha256.Sum224([]byte(password))
	want := hex.EncodeToString(sum[:])
	got := make([]byte, 56)
	if _, err := io.ReadFull(tconn, got); err != nil || string(got) != want {
		return
	}
	crlf := make([]byte, 2)
	if _, err := io.ReadFull(tconn, crlf); err != nil {
		return
	}
	// Trojan request: CMD (0x01 CONNECT) + ATYP + addr + port + CRLF.
	cmd := make([]byte, 1)
	if _, err := io.ReadFull(tconn, cmd); err != nil || cmd[0] != 0x01 {
		return
	}
	atyp := make([]byte, 1)
	if _, err := io.ReadFull(tconn, atyp); err != nil {
		return
	}
	var host string
	switch atyp[0] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(tconn, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 3:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(tconn, lb); err != nil {
			return
		}
		nb := make([]byte, int(lb[0]))
		if _, err := io.ReadFull(tconn, nb); err != nil {
			return
		}
		host = string(nb)
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(tconn, b); err != nil {
			return
		}
		host = net.IP(b).String()
	default:
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(tconn, pb); err != nil {
		return
	}
	if _, err := io.ReadFull(tconn, crlf); err != nil {
		return
	}
	target := net.JoinHostPort(host, fmt.Sprint(int(pb[0])<<8|int(pb[1])))
	out, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer out.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(out, tconn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(tconn, out); done <- struct{}{} }()
	<-done
}

// TestSpoofProbeEngineFailureIsReported: a dead engine must fail the
// probe with the engine's own [ERROR] text and must not leave the
// spoof front port published.
func TestSpoofProbeEngineFailureIsReported(t *testing.T) {
	t.Setenv("SPOOFRELAY_DELAY_MS", "-1")
	buildSpoofRelayMock(t)
	coreBin, xrayBin := testCoreBins(t)

	settings := DefaultSettings()
	settings.SNISelectedIP = "127.0.0.1"
	settings.SNISelectedSNI = "decoy.example.test"
	profile := &Profile{
		ID: "spoof-dead", Name: "spoof-dead", Core: CoreSpoof,
		Protocol: "trojan", Address: "decoy.example.test", Port: 443,
		IDOrPassword: "pw", TLS: true, ServerName: "decoy.example.test",
	}

	logs := make(chan LogEntry, 2048)
	cm := NewCoreManager(NewSingBoxManager(coreBin, logs), NewXrayManager(xrayBin, "", logs))
	cm.SetSpoofManager(NewSpoofManager(logs))

	_, err := cm.EphemeralURLTest(profile, settings, "http://127.0.0.1:1/", 3000, probeOwnerProxies)
	if err == nil {
		t.Fatal("probe succeeded although the engine died during startup")
	}
	if !strings.Contains(err.Error(), "mock engine cannot start") {
		t.Fatalf("probe error = %q, want the engine's own [ERROR] text", err)
	}
	if _, live := currentSpoofFrontPort(); live {
		t.Fatal("spoof front port still published after failed engine start")
	}
}

func TestSpoofProfileEphemeralPing(t *testing.T) {
	// Engine bring-up slower than the ephemeral core's dial: the old
	// code failed here, the readiness wait absorbs it.
	t.Setenv("SPOOFRELAY_DELAY_MS", "1500")
	buildSpoofRelayMock(t)
	coreBin, xrayBin := testCoreBins(t)

	var hits int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		fmt.Fprint(w, "spoof-probe-ok")
	}))
	defer origin.Close()

	trojanPort := startTrojanTLSServer(t, "pw")

	settings := DefaultSettings()
	settings.SNISelectedIP = "127.0.0.1"
	settings.SNISelectedSNI = "decoy.example.test"

	profile := &Profile{
		ID: "spoof-eph", Name: "spoof-eph", Core: CoreSpoof,
		Protocol: "trojan", Address: "decoy.example.test", Port: trojanPort,
		IDOrPassword: "pw", TLS: true, ServerName: "decoy.example.test",
		AllowInsecure: true,
	}

	logs := make(chan LogEntry, 2048)
	cm := NewCoreManager(NewSingBoxManager(coreBin, logs), NewXrayManager(xrayBin, "", logs))
	cm.SetSpoofManager(NewSpoofManager(logs))

	start := time.Now()
	res, err := cm.EphemeralURLTest(profile, settings, origin.URL+"/", 15000, probeOwnerProxies)
	if err != nil {
		drainLogs(t, logs)
		t.Fatalf("EphemeralURLTest: %v", err)
	}
	if res == nil || res.Error != "" || res.LatencyMs < 0 {
		drainLogs(t, logs)
		t.Fatalf("bad probe result: %+v", res)
	}
	if elapsed := time.Since(start); elapsed < 1500*time.Millisecond {
		t.Fatalf("probe returned after %v, want >= engine delay", elapsed)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		drainLogs(t, logs)
		t.Fatalf("origin hits = %d, want 1 (probe must measure a real round trip, not a proxy error page)", got)
	}
	t.Logf("spoof probe latency: %d ms", res.LatencyMs)
}

func TestSpoofProfilePingUsesTemporaryEngineWhenFrontIsLive(t *testing.T) {
	buildSpoofRelayMock(t)
	coreBin, xrayBin := testCoreBins(t)
	t.Cleanup(clearSpoofFrontPort)

	stalePort, err := freePort()
	if err != nil {
		t.Fatalf("pick stale front port: %v", err)
	}
	setSpoofFrontPort(stalePort)

	var hits int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		fmt.Fprint(w, "current-settings-probe-ok")
	}))
	defer origin.Close()

	trojanPort := startTrojanTLSServer(t, "pw")
	settings := DefaultSettings()
	settings.SNISelectedIP = "127.0.0.1"
	settings.SNISelectedSNI = "decoy.example.test"
	profile := &Profile{
		ID: "spoof-current", Name: "spoof-current", Core: CoreSpoof,
		Protocol: "trojan", Address: "decoy.example.test", Port: trojanPort,
		IDOrPassword: "pw", TLS: true, ServerName: "decoy.example.test",
		AllowInsecure: true,
	}

	logs := make(chan LogEntry, 2048)
	cm := NewCoreManager(NewSingBoxManager(coreBin, logs), NewXrayManager(xrayBin, "", logs))
	cm.SetSpoofManager(NewSpoofManager(logs))

	res, err := cm.EphemeralURLTest(profile, settings, origin.URL+"/", 15000, probeOwnerProxies)
	if err != nil {
		drainLogs(t, logs)
		t.Fatalf("EphemeralURLTest reused the stale live front: %v", err)
	}
	if res == nil || res.Error != "" || res.LatencyMs < 0 {
		drainLogs(t, logs)
		t.Fatalf("bad probe result: %+v", res)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("origin hits = %d, want 1", got)
	}
	if port, live := currentSpoofFrontPort(); !live || port != stalePort {
		t.Fatalf("probe changed the live front port: %d/%v, want %d", port, live, stalePort)
	}
}

// A spoof probe owns the process-wide front port only while its
// throwaway engine runs — and its teardown cleared that slot
// unconditionally. A connect that commits during the probe publishes its
// own engine's port, so the probe's cleanup took the LIVE port down: the
// connection stayed up with no front published, every later config
// rendered direct (DPI sees the real SNI), and later probes dialled a slot
// nobody owns.
func TestSpoofProbeTeardownKeepsAConnectionsFrontPort(t *testing.T) {
	buildSpoofRelayMock(t)
	coreBin, xrayBin := testCoreBins(t)
	t.Cleanup(clearSpoofFrontPort)
	clearSpoofFrontPort()

	// The port a concurrent connect would publish for its own engine —
	// not the probe's throwaway one.
	const connectPort = 41511
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSpoofFrontPort(connectPort)
		fmt.Fprint(w, "spoof-probe-ok")
	}))
	defer origin.Close()

	trojanPort := startTrojanTLSServer(t, "pw")
	settings := DefaultSettings()
	settings.SNISelectedIP = "127.0.0.1"
	settings.SNISelectedSNI = "decoy.example.test"
	profile := &Profile{
		ID: "spoof-race", Name: "spoof-race", Core: CoreSpoof,
		Protocol: "trojan", Address: "decoy.example.test", Port: trojanPort,
		IDOrPassword: "pw", TLS: true, ServerName: "decoy.example.test",
		AllowInsecure: true,
	}

	logs := make(chan LogEntry, 2048)
	cm := NewCoreManager(NewSingBoxManager(coreBin, logs), NewXrayManager(xrayBin, "", logs))
	cm.SetSpoofManager(NewSpoofManager(logs))

	if _, err := cm.EphemeralURLTest(profile, settings, origin.URL+"/", 15000, probeOwnerProxies); err != nil {
		drainLogs(t, logs)
		t.Fatalf("EphemeralURLTest: %v", err)
	}
	if p, ok := currentSpoofFrontPort(); !ok || p != connectPort {
		t.Fatalf("the probe's teardown took the connect's front port down: %d/%v, want %d still published", p, ok, connectPort)
	}
}

// readSpoofRelayConfig parses the config the relay mock was spawned with.
// The mock writes it synchronously before binding, and Start only returns
// after the readiness line, so it exists by the time a probe finishes.
func readSpoofRelayConfig(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read engine config: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse engine config: %v\n%s", err, raw)
	}
	return cfg
}

func endpointOf(t *testing.T, cfg map[string]any) (string, int) {
	t.Helper()
	eps, ok := cfg["ENDPOINTS"].([]any)
	if !ok || len(eps) == 0 {
		t.Fatalf("ENDPOINTS = %v, want at least one entry", cfg["ENDPOINTS"])
	}
	ep, ok := eps[0].(map[string]any)
	if !ok {
		t.Fatalf("ENDPOINTS[0] = %v, want an object", eps[0])
	}
	ip, _ := ep["ip"].(string)
	port, _ := ep["port"].(float64)
	return ip, int(port)
}

func fakeSNIsOf(cfg map[string]any) []string {
	raw, _ := cfg["FAKE_SNIS"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// TestSpoofEligibleDirectProfilePingUsesEngineSettings is the Proxies
// ping path for a stale direct-domain import: Connect rescues it to the
// spoof engine, so the ping must do the same and render the SNI tab's
// current Plan A/manual-endpoint/engine options — not dial the domain
// directly.
func TestSpoofEligibleDirectProfilePingUsesEngineSettings(t *testing.T) {
	cfgOut := filepath.Join(t.TempDir(), "engine-config.json")
	t.Setenv("SPOOFRELAY_CONFIG_OUT", cfgOut)
	buildSpoofRelayMock(t)
	coreBin, xrayBin := testCoreBins(t)

	var hits int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		fmt.Fprint(w, "direct-rescue-probe-ok")
	}))
	defer origin.Close()

	trojanPort := startTrojanWSTLSServer(t, "pw")
	settings := DefaultSettings()
	settings.SNIConfig = SNIConfig{
		Plan: "A", ManualIP: "127.0.0.1", Method: "padding",
		Fingerprint: "chrome", QUICMode: "block", IPMode: "ipv4",
		HandshakeTimeout: 2.5, MaxConnections: 77, FakeDelay: 0.25,
		SeqOverlap: 3, PaddingSize: 17,
	}
	settings.SNISelectedSNI = "decoy.example.test"
	profile := &Profile{
		ID: "direct-rescue", Name: "direct-rescue", Core: CoreSingBox,
		Protocol: "trojan", Address: "decoy.example.test", Port: trojanPort,
		IDOrPassword: "pw", TLS: true, Network: "ws",
		ServerName: "decoy.example.test", AllowInsecure: true,
	}

	logs := make(chan LogEntry, 2048)
	cm := NewCoreManager(NewSingBoxManager(coreBin, logs), NewXrayManager(xrayBin, "", logs))
	cm.SetSpoofManager(NewSpoofManager(logs))

	res, err := cm.EphemeralURLTest(profile, settings, origin.URL+"/", 15000, probeOwnerProxies)
	if err != nil {
		if raw, readErr := os.ReadFile(cfgOut); readErr == nil {
			t.Logf("engine config: %s", raw)
		}
		drainLogs(t, logs)
		t.Fatalf("EphemeralURLTest: %v", err)
	}
	if res == nil || res.Error != "" || res.LatencyMs < 0 {
		drainLogs(t, logs)
		t.Fatalf("bad probe result: %+v", res)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		drainLogs(t, logs)
		t.Fatalf("origin hits = %d, want 1 (the probe did not ride the spoof engine)", got)
	}
	if profile.Core != CoreSingBox {
		t.Fatalf("probe mutated the stored profile's core to %v", profile.Core)
	}

	cfg := readSpoofRelayConfig(t, cfgOut)
	if cfg["BYPASS_METHOD"] != "padding" || cfg["TLS_FINGERPRINT"] != "chrome" ||
		cfg["QUIC_MODE"] != "block" || cfg["IP_MODE"] != "ipv4" ||
		cfg["HANDSHAKE_TIMEOUT"] != 2.5 || cfg["MAX_CONNECTIONS"] != float64(77) ||
		cfg["FAKE_DELAY"] != 0.25 || cfg["SEQ_OVERLAP"] != float64(3) ||
		cfg["PADDING_SIZE"] != float64(17) {
		t.Fatalf("probe rendered %v, want the SNI tab's engine options", cfg)
	}
	if cfg["CONNECT_OVERRIDE"] != "127.0.0.1" {
		t.Fatalf("CONNECT_OVERRIDE = %v, want Plan A's manual endpoint", cfg["CONNECT_OVERRIDE"])
	}
	if _, ok := cfg["RESOLVE_SNI"]; ok {
		t.Fatalf("probe rendered RESOLVE_SNI with a manual IP: %v", cfg)
	}
	if ip, port := endpointOf(t, cfg); ip != "127.0.0.1" || port != trojanPort {
		t.Fatalf("endpoint = %s:%d, want 127.0.0.1:%d (Plan A manual endpoint)", ip, port, trojanPort)
	}
	found := false
	for _, sni := range fakeSNIsOf(cfg) {
		if sni == "decoy.example.test" {
			found = true
		}
	}
	if !found {
		t.Fatalf("FAKE_SNIS = %v, want the SNI tab's pinned decoy", fakeSNIsOf(cfg))
	}
}

// TestSpoofEligibleLoopbackProfilePingUsesEngine covers the legacy
// chained shape: nothing listens on its 127.0.0.1 port, Connect rescues
// it to the spoof engine, and the ping must too (previously it dialled
// the dead local port). The mock relays to the real trojan stand-in via
// SPOOFRELAY_TARGET because the engine's loopback target is always 443.
func TestSpoofEligibleLoopbackProfilePingUsesEngine(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for a dead port: %v", err)
	}
	deadPort := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	trojanPort := startTrojanWSTLSServer(t, "pw")
	cfgOut := filepath.Join(t.TempDir(), "engine-config.json")
	t.Setenv("SPOOFRELAY_CONFIG_OUT", cfgOut)
	t.Setenv("SPOOFRELAY_TARGET", fmt.Sprintf("127.0.0.1:%d", trojanPort))
	buildSpoofRelayMock(t)
	coreBin, xrayBin := testCoreBins(t)

	var hits int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		fmt.Fprint(w, "loopback-rescue-probe-ok")
	}))
	defer origin.Close()

	settings := DefaultSettings()
	settings.SNIConfig = SNIConfig{Plan: "B", Method: "wrong_seq", Fingerprint: "firefox"}
	settings.SNISelectedIP = "127.0.0.1"
	settings.SNISelectedSNI = "decoy.example.test"
	profile := &Profile{
		ID: "loopback-rescue", Name: "loopback-rescue", Core: CoreSingBox,
		Protocol: "trojan", Address: "127.0.0.1", Port: deadPort,
		IDOrPassword: "pw", TLS: true, Network: "ws",
		ServerName: "decoy.example.test", AllowInsecure: true,
	}

	logs := make(chan LogEntry, 2048)
	cm := NewCoreManager(NewSingBoxManager(coreBin, logs), NewXrayManager(xrayBin, "", logs))
	cm.SetSpoofManager(NewSpoofManager(logs))

	res, err := cm.EphemeralURLTest(profile, settings, origin.URL+"/", 15000, probeOwnerProxies)
	if err != nil {
		drainLogs(t, logs)
		t.Fatalf("EphemeralURLTest: %v", err)
	}
	if res == nil || res.Error != "" || res.LatencyMs < 0 {
		drainLogs(t, logs)
		t.Fatalf("bad probe result: %+v", res)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		drainLogs(t, logs)
		t.Fatalf("origin hits = %d, want 1 (the probe dialled the dead local port instead of the engine)", got)
	}
	if profile.Core != CoreSingBox {
		t.Fatalf("probe mutated the stored profile's core to %v", profile.Core)
	}

	cfg := readSpoofRelayConfig(t, cfgOut)
	if cfg["BYPASS_METHOD"] != "wrong_seq" || cfg["TLS_FINGERPRINT"] != "firefox" {
		t.Fatalf("probe rendered %v, want Plan B's engine options", cfg)
	}
	if _, ok := cfg["CONNECT_OVERRIDE"]; ok {
		t.Fatalf("Plan B rendered CONNECT_OVERRIDE: %v", cfg)
	}
	if ip, port := endpointOf(t, cfg); ip != "127.0.0.1" || port != 443 {
		t.Fatalf("endpoint = %s:%d, want the loopback shape's 127.0.0.1:443", ip, port)
	}
}
