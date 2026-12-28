package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apache/thrift/lib/go/thrift"

	gen "nekogo/thriftgen"
)

// SingBoxManager starts nekogo_core.exe as a child process and talks to it
// over its Apache Thrift RPC interface (core/server/gen/libcore.thrift).
//
// The core is launched as:
//
//	nekogo_core core -address 127.0.0.1 -port <free-port>
//
// and serves LibcoreService on that TCP address.
type SingBoxManager struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	client  *gen.LibcoreServiceClient
	trans   thrift.TTransport
	addr    string
	running bool
	// stopRequested marks an in-flight Stop. The core can exit from the
	// Stop RPC before running is cleared, and that exit is a clean stop,
	// not an EngineExit.
	stopRequested bool
	// childDone closes once watchChild has reaped the active child, so Stop
	// can wait for the process to actually exit before returning (an
	// immediate Reconnect must not overlap two TUN cores). Guarded by mu.
	childDone chan struct{}
	// pathMu guards corePath alone (BUG-022): SaveSettings swaps it
	// while CoreVersion/resolveCore read it. A dedicated lock (not mu,
	// which Start holds across its multi-second probe) keeps settings
	// saves from blocking behind a hung connect.
	pathMu   sync.RWMutex
	corePath string
	logCh    chan LogEntry
	// recent keeps the child's last output lines for an EngineExit.
	recent      lineRing
	startedAt   time.Time
	exitHandler func(EngineExit)
	// Ephemeral test instance: fully separate process/transport so a
	// latency probe never disturbs the active connection above.
	ephCmd     *exec.Cmd
	ephClient  *gen.LibcoreServiceClient
	ephTrans   thrift.TTransport
	ephAddr    string
	ephRunning bool
	// lastProbeURL remembers the most recent Test-RPC probe target so
	// QueryURLTest rows (which carry no URL) can be stamped. Guarded
	// by mu like the rest.
	lastProbeURL string
	// startEpoch invalidates in-flight Start/EphemeralRun probes: Stop
	// (or a superseding Start) bumps it, and the probe commits its
	// running state only if the epoch is unchanged (BUG-004). Guarded
	// by mu.
	startEpoch uint64
	ephEpoch   uint64
	// traffic is NekoGo's cumulative traffic ledger. The core's own
	// counter drops whenever its closed-connection window slides (see
	// traffic_total.go), so the GUI keeps the authoritative total.
	traffic trafficTotals
}

var thriftConf = &thrift.TConfiguration{
	ConnectTimeout: 3 * time.Second,
	SocketTimeout:  30 * time.Second,
	MaxMessageSize: 1024 * 1024 * 50,
}

// thriftProtoFact builds request/response protocols for the shared client.
var thriftProtoFact = thrift.NewTBinaryProtocolFactoryConf(thriftConf)

// dialRPCAddr opens a fresh Thrift transport+client to addr.
func dialRPCAddr(addr string) (thrift.TTransport, *gen.LibcoreServiceClient, error) {
	trans := thrift.NewTSocketConf(addr, thriftConf)
	if trans == nil {
		return nil, nil, fmt.Errorf("create thrift socket for %s", addr)
	}
	if err := trans.Open(); err != nil {
		return nil, nil, fmt.Errorf("open thrift transport: %w", err)
	}
	return trans, gen.NewLibcoreServiceClientFactory(trans, thriftProtoFact), nil
}

// isTransportErr reports whether err looks like a broken transport (as
// opposed to an application-level RPC error, which must NOT trigger a
// reconnect).
func isTransportErr(err error) bool {
	if err == nil {
		return false
	}
	var texc thrift.TTransportException
	if errors.As(err, &texc) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

// withClient runs fn against the current client, reopening the transport
// exactly once on transport-level failure. Application-level errors pass
// through untouched. No reconnect storm: one retry per call.
func (m *SingBoxManager) withClient(fn func(*gen.LibcoreServiceClient) error) error {
	m.mu.Lock()
	client, trans, addr := m.client, m.trans, m.addr
	m.mu.Unlock()
	if client == nil || trans == nil {
		return fmt.Errorf("transport not initialized")
	}
	callErr := fn(client)
	if callErr == nil {
		return nil
	} else if !isTransportErr(callErr) {
		return callErr
	}
	m.log("warn", "[rpc] transport error, reconnecting")
	newTrans, newClient, dialErr := dialRPCAddr(addr)
	if dialErr != nil {
		m.log("error", fmt.Sprintf("[rpc] reconnect failed: %v", dialErr))
		return callErr
	}
	m.mu.Lock()
	if m.trans == trans {
		// Still our generation: swap it in.
		if m.trans != nil {
			_ = m.trans.Close()
		}
		m.trans, m.client = newTrans, newClient
	} else {
		// A concurrent call already reconnected; drop ours.
		_ = newTrans.Close()
		newClient = m.client
	}
	m.mu.Unlock()
	m.log("info", "[rpc] reconnect ok")
	if newClient == nil {
		return callErr
	}
	return fn(newClient)
}

// NewSingBoxManager creates a manager. corePath may be empty (auto-detect:
// settings override, then executable directory, then PATH).
func NewSingBoxManager(corePath string, logCh chan LogEntry) *SingBoxManager {
	return &SingBoxManager{corePath: corePath, logCh: logCh}
}

// SetExitHandler registers the cross-engine death report callback
// (CoreManager.handleEngineExit). Called once at wiring time.
func (m *SingBoxManager) SetExitHandler(fn func(EngineExit)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.exitHandler = fn
}

func (m *SingBoxManager) log(level, msg string) {
	if m.logCh == nil {
		return
	}
	// Best-effort: the pump writes a file per entry, so a slow/dead
	// LogOutputPath fills the channel, and several call sites (Start's
	// commit, Stop) hold m.mu — a blocking send would freeze the manager
	// and every poll behind it.
	select {
	case m.logCh <- LogEntry{Level: level, Source: "sing-box", Message: msg, Time: time.Now().Format(time.RFC3339)}:
	default:
	}
}

// getCorePath reads the settings corePath override under pathMu.
func (m *SingBoxManager) getCorePath() string {
	m.pathMu.RLock()
	defer m.pathMu.RUnlock()
	return m.corePath
}

// setCorePath swaps the settings corePath override under pathMu.
func (m *SingBoxManager) setCorePath(p string) {
	m.pathMu.Lock()
	defer m.pathMu.Unlock()
	m.corePath = p
}

// resolveCore finds nekogo_core.exe (the custom Thrift core): the
// settings override, then bin\ next to nekogo.exe (shipped layout), then
// the exe's own folder (legacy portable copies), then PATH. During the
// rename transition it also accepts the old nekobox_core name, so configs
// and folders from older installs keep working.
//
// It never resolves the official sing-box CLI: that binary answers no
// Thrift RPC and belongs to Settings.UpstreamCorePath.
func (m *SingBoxManager) resolveCore() (string, error) {
	if p := m.getCorePath(); p != "" {
		if _, err := os.Stat(p); err == nil {
			if isOfficialSingBoxName(p) {
				return "", fmt.Errorf("corePath %q is the official sing-box CLI; the custom engine needs nekogo_core.exe (use upstreamCorePath for the official binary)", p)
			}
			return p, nil
		}
		// The installer may have replaced an old-named binary with the new
		// one while the saved override still names the old path. Try the
		// sibling name before declaring the core missing.
		if alt, ok := corePathAlias(p); ok {
			if _, err := os.Stat(alt); err == nil {
				log.Printf("[core] corePath %q is missing; using %q", p, alt)
				return alt, nil
			}
		}
		return "", fmt.Errorf("core not found at %q", p)
	}
	if c, ok := firstEngineFile(coreExeName(coreExeBase), coreExeBase); ok {
		return c, nil
	}
	if c, ok := firstEngineFile(coreExeName(legacyCoreExeBase), legacyCoreExeBase); ok {
		log.Printf("[core] using legacy core %q; the bundled binary is now %s", c, coreExeName(coreExeBase))
		return c, nil
	}
	for _, name := range coreExeCandidates() {
		if p, err := exec.LookPath(name); err == nil {
			if strings.Contains(strings.ToLower(filepath.Base(p)), legacyCoreExeBase) {
				log.Printf("[core] using legacy core %q from PATH; the bundled binary is now %s", p, coreExeName(coreExeBase))
			}
			return p, nil
		}
	}
	return "", fmt.Errorf("nekogo_core executable not found (place %s in bin next to nekogo or set corePath in settings)", coreExeName(coreExeBase))
}

// corePathAlias maps a configured core path to its renamed sibling in the
// same directory: old -> new and new -> old. Only recognised core basenames
// are rewritten; arbitrary files are left alone.
func corePathAlias(p string) (string, bool) {
	dir, base := filepath.Split(p)
	name := strings.ToLower(base)
	switch name {
	case strings.ToLower(coreExeName(legacyCoreExeBase)), strings.ToLower(legacyCoreExeBase):
		return filepath.Join(dir, coreExeName(coreExeBase)), true
	case strings.ToLower(coreExeName(coreExeBase)), strings.ToLower(coreExeBase):
		return filepath.Join(dir, coreExeName(legacyCoreExeBase)), true
	}
	return "", false
}

// freePort implements bind-then-handover: bind 127.0.0.1:0, capture the
// kernel-assigned port, close immediately and hand the port number to the
// manager. Residual TOCTOU window: another process could bind the port
// between Close and the core's listen. Unavoidable without SO_REUSEPORT
// gymnastics or fd-passing; callers treat "address in use" startup
// failures as retryable errors.
func freePort() (int, error) {
	for attempt := 0; attempt < 25; attempt++ {
		port, err := freePortCandidate()
		if err != nil {
			return 0, err
		}
		if !connectPortReserved(port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free loopback port outside the ones this connect already needs")
}

// freePortHook stands in for the kernel's port assignment in tests, so a
// picker can be aimed at a number it must refuse.
var freePortHook func() (int, error)

// freePortCandidate binds 127.0.0.1:0, captures the kernel-assigned port
// and closes the socket again. The port is free at this instant and may
// not be by the next: the caller hands it to a child that binds it later.
func freePortCandidate() (int, error) {
	if freePortHook != nil {
		return freePortHook()
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port, nil
}

// freePortTCPAndUDP picks a loopback port free for both protocols. The
// Aether engine can bind the same number for TCP and UDP (WARP listener,
// scan sockets), so a TCP-only probe is not enough (PattN PortsProblem
// probes both). The TOCTOU window after Close remains, as with freePort.
func freePortTCPAndUDP() (int, error) {
	port, err := freePort()
	if err != nil {
		return 0, err
	}
	u, udpErr := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if udpErr == nil {
		_ = u.Close()
		return port, nil
	}
	// Asking the kernel again is not a retry: it answers a :0 bind with
	// the next ephemeral number, and Windows reserves contiguous UDP
	// bands inside that range (WinNAT/Hyper-V), so every attempt lands in
	// the band the last one was refused in — measured as five refusals
	// from 64844 to 64878 inside the reserved 64826-65025. Jump instead.
	for attempt := 0; attempt < 32; attempt++ {
		port := 49152 + rand.IntN(65536-49152)
		if !connectPortReserved(port) && portFreeTCPAndUDP(port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no loopback port free for TCP and UDP: %w", udpErr)
}

// portFreeTCPAndUDP probe-binds [port] on both protocols and hands it
// back, the check a listener the app numbers itself needs before a child
// is told to bind it.
func portFreeTCPAndUDP(port int) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = ln.Close()
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return false
	}
	_ = pc.Close()
	return true
}

// startAborted reports whether the given Start epoch was invalidated by
// a concurrent Stop (or a superseding Start). Callers must NOT hold m.mu.
func (m *SingBoxManager) startAborted(epoch uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startEpoch != epoch
}

// Start launches the core with the given profile and loads the generated
// sing-box config via RPC Start.
//
// Lifecycle (BUG-004): only fast setup runs under m.mu. The multi-second
// readiness probe and Start RPC run UNLOCKED so Stop, GetStats and
// IsRunning stay responsive; the running state commits under lock only
// when our epoch is still current, otherwise the child is torn down and
// Start reports an abort instead of a stale success.
func (m *SingBoxManager) Start(profile *Profile, settings Settings) error {
	// The mixed inbound is a fixed port, so a collision is not bad luck:
	// every attempt fails identically until whatever holds it lets go,
	// which is why users "click Connect until it works". Refuse (or wait
	// the release out) before spawning, and outside the lock so the grace
	// window cannot stall Stop or the stats poll (BUG-004 lifecycle).
	if m.IsRunning() {
		return fmt.Errorf("sing-box already running")
	}
	if err := preflightSingBoxPorts(profile, settings); err != nil {
		return err
	}
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return fmt.Errorf("sing-box already running")
	}
	m.startEpoch++
	epoch := m.startEpoch
	m.stopRequested = false
	core, err := m.resolveCore()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	port, err := freePort()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cfg, err := BuildSingBoxConfig(profile, settings)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	cmd := exec.Command(core, "core", "-address", "127.0.0.1", "-port", fmt.Sprint(port))
	setHideWindow(cmd)
	// Advanced Phase H: pass the GUI log level to the child core env
	// (best-effort; a child that ignores it gets a one-time warning).
	cmd.Env = childEnvWithLogLevel(os.Environ(), settings.LogLevel, func(msg string) {
		m.log("warn", msg)
	})
	stdoutW := &logWriter{ch: m.logCh, source: "sing-box", ring: &m.recent}
	stderrW := &logWriter{ch: m.logCh, source: "sing-box", ring: &m.recent}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	m.recent.reset()
	m.startedAt = time.Now()
	if settings.PrivilegeSplit && helperAvailable() {
		// Feature 44: the TUN (Wintun) engine runs from the elevated helper
		// while the GUI stays unelevated. cmd becomes an identity token whose
		// kill/wait route through helperCmdProcs.
		rawArgs := []string{"core", "-address", "127.0.0.1", "-port", fmt.Sprint(port)}
		hp, _, _, herr := currentHelper().spawn(helperSpawnSpec{
			Exe:    core,
			Args:   rawArgs,
			Env:    cmd.Env,
			Stdout: stdoutW,
			Stderr: stderrW,
		})
		if herr != nil {
			m.mu.Unlock()
			return fmt.Errorf("start nekogo_core via helper: %w", herr)
		}
		cmd = &exec.Cmd{Path: core, Args: append([]string{core}, rawArgs...), Env: cmd.Env}
		registerHelperCmd(cmd, hp)
	} else if err := cmd.Start(); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("start nekogo_core: %w", err)
	}
	// watchChild owns Wait() from here on; no other path may Wait on
	// this cmd. The exited channel turns an instant crash into a fast
	// error instead of a full 15s RPC spin; childDone closes only after
	// Wait has reaped the process.
	exited := make(chan error, 1)
	childDone := make(chan struct{})
	go func() {
		defer close(childDone)
		m.watchChild(cmd, exited)
	}()
	m.mu.Unlock()

	// Wait for the RPC socket (no lock held: Stop bumps the epoch and
	// returns promptly; we notice below).
	deadline := time.Now().Add(15 * time.Second)
	for {
		if m.startAborted(epoch) {
			killCmd(cmd)
			return fmt.Errorf("sing-box start aborted (concurrent stop)")
		}
		select {
		case err := <-exited:
			killCmd(cmd)
			if m.startAborted(epoch) {
				return fmt.Errorf("sing-box start aborted (concurrent stop)")
			}
			return fmt.Errorf("nekogo_core exited during startup: %v", err)
		default:
		}
		c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			killCmd(cmd)
			if m.startAborted(epoch) {
				return fmt.Errorf("sing-box start aborted (concurrent stop)")
			}
			return fmt.Errorf("nekogo_core RPC not ready at %s", addr)
		}
		time.Sleep(200 * time.Millisecond)
	}
	trans, client, err := dialRPCAddr(addr)
	if err != nil {
		killCmd(cmd)
		if m.startAborted(epoch) {
			return fmt.Errorf("sing-box start aborted (concurrent stop)")
		}
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	resp, err := client.Start(ctx, &gen.LoadConfigReq{CoreConfig: cfg})
	cancel()
	if err != nil {
		trans.Close()
		killCmd(cmd)
		if m.startAborted(epoch) {
			return fmt.Errorf("sing-box start aborted (concurrent stop)")
		}
		return fmt.Errorf("core Start RPC: %w", err)
	}
	if resp.GetError() != "" {
		rpcErr := fmt.Errorf("core Start: %s", resp.GetError())
		trans.Close()
		killCmd(cmd)
		if m.startAborted(epoch) {
			return fmt.Errorf("sing-box start aborted (concurrent stop)")
		}
		return rpcErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.startEpoch != epoch {
		// Stop ran during our probe/RPC: tear down and refuse to
		// commit a stale running state. The core already loaded the
		// config, so ask it to close its Box (TUN teardown) before killing
		// the process, then wait for it to exit before returning.
		trans.Close()
		requestCoreStop(addr)
		killCmd(cmd)
		if !m.waitChildExit(cmd, childDone, coreStopExitTimeout) {
			m.log("warn", "aborted nekogo_core did not exit after terminate")
		}
		return fmt.Errorf("sing-box start aborted (concurrent stop)")
	}
	m.cmd = cmd
	m.client = client
	m.trans = trans
	m.addr = addr
	m.running = true
	m.childDone = childDone
	// A new core session starts a new traffic ledger: the counters of
	// the previous session are gone with the previous process.
	m.traffic.reset()
	m.log("info", fmt.Sprintf("nekogo_core started (profile %q)", profile.Name))
	return nil
}

// watchChild reaps the child and flips running=false on unexpected death.
// It owns cmd.Wait(): Start failure paths only Kill (never Wait), and
// Stop only signals. The (buffered) exited channel, when non-nil,
// receives the Wait result for the startup probe.
func (m *SingBoxManager) watchChild(cmd *exec.Cmd, exited chan<- error) {
	err := waitCmd(cmd)
	// Signal BEFORE taking the mutex: the startup probe holds m.mu
	// while waiting on this channel, so locking first would deadlock
	// the early-death report into the full 15s RPC spin.
	if exited != nil {
		select {
		case exited <- err:
		default:
		}
	}
	m.mu.Lock()
	current := m.cmd == cmd && m.running && !m.stopRequested
	if m.cmd == cmd {
		m.cmd = nil
		m.running = false
		m.childDone = nil
	}
	m.stopRequested = false
	handler := m.exitHandler
	started := m.startedAt
	m.mu.Unlock()
	if exited != nil {
		select {
		case exited <- err:
		default:
		}
	}
	if !current {
		m.log("info", "nekogo_core stopped")
		return
	}
	ev := newEngineExit("sing-box", cmd, err, started, m.recent.tail(engineLastLines))
	m.log("warn", ev.Summary())
	if handler != nil {
		handler(ev)
	}
}

// Stop unloads the config and kills the core process.
// watchChild owns Wait(); Stop only signals and waits for the reaping.
// It bumps startEpoch first so an in-flight Start probe aborts instead
// of committing behind us (BUG-004); Stop itself never blocks on the
// probe because Start no longer holds the lock while probing.
const (
	// coreStopRPCTimeout must exceed the core's complete close path: the
	// Stop RPC only returns after Box.Close has removed the TUN adapter
	// and flushed its routes. A short timeout would make the GUI kill the
	// core mid-teardown, leaving stale TUN state that breaks the next
	// connect. Any final hang is still covered by killing the process
	// below.
	coreStopRPCTimeout = 25 * time.Second
	// coreStopExitTimeout bounds how long Stop waits for watchChild to reap
	// the core after it has been terminated.
	coreStopExitTimeout = 5 * time.Second
)

// requestCoreStop asks the core at addr to unload its config and waits for
// its complete teardown to finish. It uses a THROWAWAY transport: m.client's
// socket is shared with the 1s stats poll, and two concurrent Thrift calls
// on one TSocket corrupt both streams (see nettools.go). Failures are
// ignored; the caller still terminates the core process afterwards.
func requestCoreStop(addr string) {
	if addr == "" {
		return
	}
	t, c, err := dialRPCAddr(addr)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), coreStopRPCTimeout)
	_, _ = c.Stop(ctx, &gen.EmptyReq{})
	cancel()
	_ = t.Close()
}

// coreCmdStarted reports whether cmd represents a spawned process (directly
// or through the elevated helper identity token). An unstarted exec.Cmd has
// nil Process and no helper registration.
func coreCmdStarted(cmd *exec.Cmd) bool {
	return cmd != nil && (cmd.Process != nil || helperProcFor(cmd) != nil)
}

// waitChildExit waits for watchChild to reap the child. When no childDone
// channel exists (managers built directly in tests), it falls back to polling
// the running flag.
func (m *SingBoxManager) waitChildExit(cmd *exec.Cmd, done <-chan struct{}, timeout time.Duration) bool {
	if done != nil {
		t := time.NewTimer(timeout)
		defer t.Stop()
		select {
		case <-done:
			return true
		case <-t.C:
			return false
		}
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		running := m.running
		m.mu.Unlock()
		if !running {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func (m *SingBoxManager) Stop() error {
	m.mu.Lock()
	m.startEpoch++
	m.stopRequested = true
	cmd := m.cmd
	trans := m.trans
	addr := m.addr
	done := m.childDone
	m.mu.Unlock()
	// Unload first and wait for the core's reply. The core only replies
	// after Box.Close completes (TUN adapter removed, routes flushed), so
	// killing or restarting before this returns is what broke Reconnect in
	// TUN mode.
	requestCoreStop(addr)
	if trans != nil {
		trans.Close()
		m.mu.Lock()
		m.client = nil
		m.trans = nil
		m.mu.Unlock()
	}
	if !coreCmdStarted(cmd) {
		m.mu.Lock()
		if m.cmd == cmd {
			m.running = false
			m.cmd = nil
			m.childDone = nil
			m.stopRequested = false
		}
		m.mu.Unlock()
		return nil
	}
	// If watchChild already reaped the child, there is nothing left to
	// signal or wait for.
	reaped := false
	if done != nil {
		select {
		case <-done:
			reaped = true
		default:
		}
	}
	if !reaped {
		killCmd(cmd)
		if !m.waitChildExit(cmd, done, coreStopExitTimeout) {
			m.log("warn", "nekogo_core did not exit after terminate")
		}
	}
	m.mu.Lock()
	if m.cmd == cmd {
		m.cmd = nil
		m.running = false
		m.childDone = nil
	}
	m.stopRequested = false
	m.mu.Unlock()
	m.log("info", "nekogo_core stopped")
	return nil
}

// ephAborted reports whether the given ephemeral epoch was invalidated
// by a concurrent StopEphemeral (or a superseding EphemeralRun).
// Callers must NOT hold m.mu.
func (m *SingBoxManager) ephAborted(epoch uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ephEpoch != epoch
}

// watchEphemeral reaps a crashed ephemeral core (BUG-005). It owns
// cmd.Wait(); explicit teardown paths only Kill. If the instance is
// still current, the ephemeral state is cleared under lock so neither
// a zombie handle nor a stale "running" flag survives the crash.
func (m *SingBoxManager) watchEphemeral(cmd *exec.Cmd) {
	err := waitCmd(cmd)
	m.mu.Lock()
	current := m.ephCmd == cmd && m.ephRunning
	if current {
		if m.ephTrans != nil {
			m.ephTrans.Close()
			m.ephClient = nil
			m.ephTrans = nil
		}
		m.ephCmd = nil
		m.ephRunning = false
	}
	m.mu.Unlock()
	if current {
		m.log("warn", fmt.Sprintf("ephemeral nekogo_core exited unexpectedly: %v", err))
	}
}

// EphemeralRun starts a temporary core with only the profile outbound and
// a mixed inbound on 127.0.0.1:mixedPort (0 = pick a free port, reported
// back as the return value). No TUN, no system proxy. The active
// connection is untouched: all state lives in the eph* fields. A second
// call stops the previous ephemeral instance first.
//
// Like Start, the probe runs UNLOCKED with an epoch guard (BUG-004), and
// a watcher owns Wait from cmd.Start on so a crash is always reaped
// (BUG-005).
func (m *SingBoxManager) EphemeralRun(profile *Profile, settings Settings, mixedPort int) (int, error) {
	// Tear down any previous instance outside the lock first. The fresh
	// epoch for THIS run is captured after setup below (under lock),
	// so a StopEphemeral racing the teardown cannot spuriously abort
	// the new probe.
	m.mu.Lock()
	oldCmd, oldTrans, oldClient := m.stopEphemeralLocked()
	m.mu.Unlock()
	teardownEphemeral(oldCmd, oldTrans, oldClient)

	m.mu.Lock()
	if mixedPort <= 0 {
		p, err := freePort()
		if err != nil {
			m.mu.Unlock()
			return 0, err
		}
		mixedPort = p
	}
	rpcPort, err := distinctPort(mixedPort)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	core, err := m.resolveCore()
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	es := settings
	es.MixedPort = mixedPort
	es.TunEnabled = false
	cfg, err := BuildSingBoxConfig(profile, es)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", rpcPort)
	cmd := exec.Command(core, "core", "-address", "127.0.0.1", "-port", fmt.Sprint(rpcPort))
	setHideWindow(cmd)
	cmd.Env = childEnvWithLogLevel(os.Environ(), settings.LogLevel, func(msg string) {
		m.log("warn", msg)
	})
	cmd.Stdout = &logWriter{ch: m.logCh, source: "sing-box"}
	cmd.Stderr = &logWriter{ch: m.logCh, source: "sing-box"}
	if err := cmd.Start(); err != nil {
		m.mu.Unlock()
		return 0, fmt.Errorf("start ephemeral nekogo_core: %w", err)
	}
	// epoch was bumped by stopEphemeralLocked at entry and the lock has
	// been held since setup, so capturing it here is both fresh and
	// unique; the watcher owns Wait from this point on.
	epoch := m.ephEpoch
	go m.watchEphemeral(cmd)
	m.mu.Unlock()

	kill := func() {
		killCmd(cmd)
		// No Wait here: watchEphemeral owns it.
	}
	abortErr := fmt.Errorf("ephemeral sing-box start aborted (superseded)")
	deadline := time.Now().Add(15 * time.Second)
	for {
		if m.ephAborted(epoch) {
			kill()
			return 0, abortErr
		}
		c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			kill()
			if m.ephAborted(epoch) {
				return 0, abortErr
			}
			return 0, fmt.Errorf("ephemeral nekogo_core RPC not ready at %s", addr)
		}
		time.Sleep(200 * time.Millisecond)
	}
	trans := thrift.NewTSocketConf(addr, thriftConf)
	if trans == nil {
		kill()
		if m.ephAborted(epoch) {
			return 0, abortErr
		}
		return 0, fmt.Errorf("create ephemeral thrift socket for %s", addr)
	}
	if err := trans.Open(); err != nil {
		kill()
		if m.ephAborted(epoch) {
			return 0, abortErr
		}
		return 0, fmt.Errorf("open ephemeral thrift transport: %w", err)
	}
	protoFact := thrift.NewTBinaryProtocolFactoryConf(thriftConf)
	client := gen.NewLibcoreServiceClientFactory(trans, protoFact)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	resp, err := client.Start(ctx, &gen.LoadConfigReq{CoreConfig: cfg})
	cancel()
	if err != nil {
		trans.Close()
		kill()
		if m.ephAborted(epoch) {
			return 0, abortErr
		}
		return 0, fmt.Errorf("ephemeral core Start RPC: %w", err)
	}
	if resp.GetError() != "" {
		rpcErr := fmt.Errorf("ephemeral core Start: %s", resp.GetError())
		trans.Close()
		kill()
		if m.ephAborted(epoch) {
			return 0, abortErr
		}
		return 0, rpcErr
	}
	if err := waitForPort(fmt.Sprintf("127.0.0.1:%d", mixedPort), 10*time.Second); err != nil {
		_, _ = client.Stop(context.Background(), &gen.EmptyReq{})
		trans.Close()
		kill()
		if m.ephAborted(epoch) {
			return 0, abortErr
		}
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ephEpoch != epoch {
		trans.Close()
		killCmd(cmd)
		return 0, abortErr
	}
	m.ephCmd = cmd
	m.ephClient = client
	m.ephTrans = trans
	m.ephAddr = addr
	m.ephRunning = true
	return mixedPort, nil
}

// StopEphemeral stops the ephemeral instance only; the active connection
// (if any) is unaffected. Teardown runs outside the lock; the watcher
// owns Wait.
func (m *SingBoxManager) StopEphemeral() {
	m.mu.Lock()
	cmd, trans, client := m.stopEphemeralLocked()
	m.mu.Unlock()
	teardownEphemeral(cmd, trans, client)
}

// stopEphemeralLocked detaches the ephemeral instance (epoch bump plus
// state clear) and returns it for teardown outside the lock. The epoch
// bump invalidates any in-flight EphemeralRun probe. Caller must hold
// m.mu; caller must NOT hold it while tearing down.
func (m *SingBoxManager) stopEphemeralLocked() (cmd *exec.Cmd, trans thrift.TTransport, client *gen.LibcoreServiceClient) {
	m.ephEpoch++
	if !m.ephRunning {
		return nil, nil, nil
	}
	cmd, trans, client = m.ephCmd, m.ephTrans, m.ephClient
	m.ephCmd, m.ephTrans, m.ephClient = nil, nil, nil
	m.ephRunning = false
	return cmd, trans, client
}

// teardownEphemeral runs the detached ephemeral teardown (Stop RPC,
// transport close, Kill) without holding m.mu. It never Waits: the
// watchEphemeral goroutine owns Wait and reaps in the background.
func teardownEphemeral(cmd *exec.Cmd, trans thrift.TTransport, client *gen.LibcoreServiceClient) {
	if client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = client.Stop(ctx, &gen.EmptyReq{})
		cancel()
	}
	if trans != nil {
		trans.Close()
	}
	if cmdAlive(cmd) {
		killCmd(cmd)
	}
}

// IsRunning reports whether the core process is active.
func (m *SingBoxManager) IsRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

// GetStats queries QueryStats and aggregates totals.
//
// The core's counter is NOT monotonic: QueryStats sums the live
// connections plus the traffic manager's closed-connection window, and
// a connection evicted from that window disappears from the answer (its
// bytes stay in the core's private totals). The raw value therefore
// drops - the "cumulative" counter used to reset to ~0 mid-transfer.
// The GUI keeps its own cumulative ledger (traffic_total.go) and
// reports that instead, so the counter only ever grows.
func (m *SingBoxManager) GetStats() (*Stats, error) {
	m.mu.Lock()
	running := m.running
	hasClient := m.client != nil
	m.mu.Unlock()
	if !running || !hasClient {
		return &Stats{Running: false, Core: "sing-box"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var resp *gen.QueryStatsResp
	if err := m.withClient(func(client *gen.LibcoreServiceClient) error {
		r, err := client.QueryStats(ctx, &gen.EmptyReq{})
		if err != nil {
			return err
		}
		resp = r
		return nil
	}); err != nil {
		// RPC failed (withClient already retried once on transport
		// errors). When the child is still alive the API is down but
		// the connection may be fine: flag it instead of erroring so
		// the UI warns on stale counters rather than blanking them.
		m.mu.Lock()
		alive := m.running && cmdAlive(m.cmd)
		m.mu.Unlock()
		if alive {
			return &Stats{Running: true, Core: "sing-box", ApiDown: true}, nil
		}
		return nil, err
	}
	rawUp := make(map[string]int64, len(resp.GetUps()))
	for tag, v := range resp.GetUps() {
		rawUp[tag] = v
	}
	rawDown := make(map[string]int64, len(resp.GetDowns()))
	for tag, v := range resp.GetDowns() {
		rawDown[tag] = v
	}
	up, down, upByTag, downByTag := m.traffic.observe(rawUp, rawDown)
	return &Stats{Running: true, Core: "sing-box", Uplink: up, Downlink: down,
		UplinkByTag: upByTag, DownlinkByTag: downByTag}, nil
}

// CheckConfig validates a generated config without starting.
func (m *SingBoxManager) CheckConfig(profile *Profile, settings Settings) error {
	cfg, err := BuildSingBoxConfig(profile, settings)
	if err != nil {
		return err
	}
	m.mu.Lock()
	hasClient := m.client != nil
	m.mu.Unlock()
	if !hasClient {
		// No running core: bare JSON sanity check only.
		var v any
		return json.Unmarshal([]byte(cfg), &v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var resp *gen.ErrorResp
	if err := m.withClient(func(client *gen.LibcoreServiceClient) error {
		r, err := client.CheckConfig(ctx, &gen.LoadConfigReq{CoreConfig: cfg})
		if err != nil {
			return err
		}
		resp = r
		return nil
	}); err != nil {
		return err
	}
	if resp.GetError() != "" {
		return fmt.Errorf("invalid config: %s", resp.GetError())
	}
	return nil
}

// URLTest probes url through the RUNNING core's default outbound via the
// Test RPC. It requires a live connection; use EphemeralURLTest otherwise.
//
// Concurrency: uses a dedicated transport (sbTestDial), never the shared
// m.client/m.trans, so it cannot interleave Thrift frames with the 1s
// GetStats poll (BUG-001).
func (m *SingBoxManager) URLTest(url string, timeoutMs int32) ([]TestResult, error) {
	if url == "" {
		url = defaultTestURL
	}
	client, done, err := m.sbTestDial(false)
	if err != nil {
		return nil, err
	}
	defer done()
	// BUG-020: clamp before any arithmetic (int64 math + clamped value
	// on the wire, so a crafted huge timeout cannot wrap the context
	// nor arm a gigantic server-side timeout).
	timeoutMs = clampProbeTimeoutMs(timeoutMs)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(int64(timeoutMs)+5000)*time.Millisecond)
	defer cancel()
	tResp, err := client.Test(ctx, &gen.TestReq{
		TestCurrent:   true,
		URL:           url,
		TestTimeoutMs: timeoutMs,
	})
	if err != nil {
		return nil, err
	}
	var out []TestResult
	for _, r := range tResp.GetResults() {
		out = append(out, TestResult{OutboundTag: r.GetOutboundTag(), LatencyMs: r.GetLatencyMs(), Error: r.GetError()})
	}
	return out, nil
}

// ListConnections returns active connections (sing-box only) plus whether
// the server capped the list (P3-3: most recent 500, Truncated=true).
func (m *SingBoxManager) ListConnections() (*ConnectionList, error) {
	m.mu.Lock()
	client := m.client
	running := m.running
	m.mu.Unlock()
	if !running || client == nil {
		return &ConnectionList{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var lcResp *gen.ListConnectionsResp
	if err := m.withClient(func(client *gen.LibcoreServiceClient) error {
		r, err := client.ListConnections(ctx, &gen.EmptyReq{})
		if err != nil {
			return err
		}
		lcResp = r
		return nil
	}); err != nil {
		return nil, err
	}
	out := &ConnectionList{}
	if lcResp != nil {
		out.Truncated = lcResp.GetTruncated()
		for _, c := range lcResp.GetConnections() {
			out.Connections = append(out.Connections, Connection{
				ID: c.GetID(), Outbound: c.GetOutbound(), Network: c.GetNetwork(),
				Dest: c.GetDest(), Protocol: c.GetProtocol(), Domain: c.GetDomain(),
				Process: c.GetProcess(), Upload: c.GetUpload(), Download: c.GetDownload(),
			})
		}
	}
	return out, nil
}

// BuildSingBoxConfig renders a minimal sing-box config for a profile.
// Profiles carrying RawOutbound JSON have it merged as the first outbound.
//
// External chaining: when auxiliary processes (see external.go) run
// with ChainTo="proxy", the "proxy" outbound resolved below is
// wrapped by chainSingBoxProxy: it is retagged "proxy-origin" and a
// new SOCKS "proxy" outbound pointing at 127.0.0.1:<external port>
// (detouring to the origin) takes its place, so traffic flows
// proxy -> external -> origin. Route final stays "proxy". This is a
// pure config-time substitution — no core manager is involved. A
// stored full raw override (Phase G) replaces the whole config and
// skips chaining, so ordering stays deterministic.
func BuildSingBoxConfig(profile *Profile, settings Settings) (string, error) {
	// Global transport overrides (settings fragment/fingerprint):
	// render-time copy, stored profile untouched.
	profile = applyGlobalTransportOverrides(profile, settings)
	outbound := map[string]any{"tag": "proxy", "type": "direct"}
	var wgEndpoint map[string]any
	if profile.RawOutbound != "" {
		var raw map[string]any
		if err := json.Unmarshal([]byte(profile.RawOutbound), &raw); err != nil {
			return "", fmt.Errorf("rawOutbound: %w", err)
		}
		// JSON null decodes WITHOUT an error and leaves raw nil, so the
		// re-tag below would panic on a profile whose raw outbound was
		// cleared to null in a hand-edited config.json.
		if raw == nil {
			return "", fmt.Errorf("rawOutbound: want a JSON object, got null")
		}
		// Always re-tag: route.final names "proxy", so a pasted outbound
		// carrying its own tag ("vless-out") made the engine abort with
		// "default outbound not found: proxy" — and the SNI front / chain
		// rewrites look the tag up by name too.
		raw["tag"] = "proxy"
		outbound = raw
	} else if isWireGuardProfile(profile) {
		// Native WireGuard must render as a top-level endpoint: both
		// shipped sing-box builds reject the legacy wireguard outbound
		// fields, which made generated WireGuard profiles fail at Connect.
		ep, err := singBoxWireGuardEndpoint(profile)
		if err != nil {
			return "", err
		}
		wgEndpoint = ep
		outbound = ep
	} else if profile.Protocol != "" && profile.Protocol != "direct" {
		mapped, err := mapProfileToSingBoxOutbound(profile)
		if err != nil {
			return "", err
		}
		outbound = mapped
	}
	// Phase G: a stored full raw override is authoritative — it
	// replaces the whole rendered config (section overrides and the
	// TUN append below are skipped) so ordering is deterministic.
	if full, ok, err := rawCoreOverride(settings.CoreOverrides); err != nil {
		return "", err
	} else if ok {
		data, err := json.Marshal(full)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	mixedPort := settings.MixedPort
	if mixedPort <= 0 {
		mixedPort = 2080
	}
	if mixedPort > 65534 {
		return "", fmt.Errorf("mixedPort %d leaves no room for the SOCKS port (must be <= 65534)", mixedPort)
	}
	listen := inboundListenAddr(settings)
	// DNS routing depends on the mode. Without TUN the only DNS packets
	// reaching the route are a proxied lookup, so the historical direct
	// path stays. With TUN every query captured on the tunnel matches
	// this first rule: sending it "direct" leaks it to the ISP resolver
	// outside the tunnel (the "search works, YouTube does not" symptom —
	// poisoned answers resolve to dead CDN IPs), so TUN hijacks DNS into
	// the sing-box DNS module instead.
	// The Psiphon chain always exposes itself through the TUN inbound:
	// that is what routes the system's traffic into Psiphon.
	tunOn := tunActiveFor(profile, settings)
	dnsRule := map[string]any{"protocol": "dns", "outbound": "direct"}
	if tunOn {
		// Port 53 as well as the protocol: the TUN inbound marks
		// protocol=dns only for its own derived hijack address, so a query
		// to the resolver the OS already had is not recognised, falls
		// through to final:proxy, and the proxy is asked to reach the
		// user's own LAN from the far side of the tunnel. Every lookup
		// dies with the core reporting nothing wrong (PattN's logical-or).
		dnsRule = map[string]any{
			"type": "logical", "mode": "or", "action": "hijack-dns",
			"rules": []any{
				map[string]any{"port": []any{53}},
				map[string]any{"protocol": "dns"},
			},
		}
	}
	rules := []any{dnsRule}
	if tunOn {
		// The self-address drop guard, the NetBIOS/LLMNR and multicast
		// rejects and the ICMP policy, ahead of everything else: each
		// exists to stop a packet reaching an outbound that would feed
		// it back into the interface (PattN tun_singbox_rules plus the
		// guard in SingboxRoutingService).
		rules = append(tunRouteRules(settings), rules...)
	}
	route := map[string]any{
		"rules": rules,
		"final": "proxy",
	}
	if tunOn {
		// auto_route installs a default route pointing at the TUN;
		// without interface detection sing-box cannot tell which
		// interface to dial from and loops proxied traffic back into
		// the tunnel it just created.
		route["auto_detect_interface"] = true
	}
	cfg := map[string]any{
		"log": map[string]any{"level": singLogLevel(settings.LogLevel), "timestamp": true},
		"inbounds": []any{
			map[string]any{
				"type": "mixed", "tag": "mixed-in",
				"listen": listen, "listen_port": mixedPort,
			},
		},
		"route": route,
	}
	if wgEndpoint != nil {
		outbounds, endpoints := chainSingBoxEndpoint(wgEndpoint)
		cfg["outbounds"] = outbounds
		cfg["endpoints"] = endpoints
	} else {
		cfg["outbounds"] = chainSingBoxProxy(outbound)
	}
	// SNI-spoof front (sni_front.go): CoreSpoof always rides the
	// local engine listener; other cores only when loopback-addressed
	// while an engine runs. server_name/Host are never touched.
	if spoofPort, ok := spoofPortForProfile(profile, settings); ok && wgEndpoint == nil {
		applySNIFrontSingBox(cfg, spoofPort)
	}
	// SNI spoof → exit chain: the chain's outbound, the loopback inbound
	// its own dials ride, and the inbound-matched route rules.
	if spoofChainRendering(profile, settings) {
		renderSpoofChain(cfg, route)
	}
	// Optional upstream DNS (Throne parity): rendered only when the
	// user set at least one server, so default proxy-mode configs keep
	// the previous system-DNS behavior byte-for-byte.
	dnsDetour := dnsDetourForOutbound(outbound)
	dns, dnsResolver, dnsOK, err := singDNSBlock(settings, dnsDetour)
	if err != nil {
		return "", err
	}
	if dnsOK {
		cfg["dns"] = dns
		// TUN needs the bootstrap even when the user configured DNS:
		// one server with no detour of its own leaves dnsResolver
		// empty, and the proxy's hostname would then be resolved
		// through that server — which rides the proxy. Proxy mode is
		// left exactly as it rendered before.
		if tunOn && dnsResolver == "" {
			servers, _ := dns["servers"].([]any)
			dns["servers"] = append(servers, tunDNSBootstrapEntry())
			dnsResolver = dnsBootstrapTag
		}
		// A hostname-addressed resolver cannot resolve its own name
		// without a bootstrap path, and sing-box refuses to start a
		// multi-server block that has no default domain resolver. Both
		// are answered by the same tag returned above.
		if dnsResolver != "" {
			route["default_domain_resolver"] = map[string]any{"server": dnsResolver}
		}
		// The resolver and the rule that feeds it must use the same
		// outbound, otherwise proxied lookups leak to "direct". Only
		// rewrite when the user actually configured DNS, so default
		// proxy-mode configs stay byte-for-byte unchanged; TUN hijacks
		// DNS instead, so it keeps no outbound on the rule.
		if dnsDetour != "" && !tunOn {
			dnsRule["outbound"] = dnsDetour
		}
	} else if tunOn {
		// TUN leaves no system resolver to fall back on (every query
		// is hijacked into the module), so it needs servers of its
		// own. The user's explicit DnsRemote/DnsDirect wins above;
		// this default only fills the gap.
		//
		// The bootstrap has to be named here as well. Without
		// default_domain_resolver sing-box resolves the proxy's own
		// hostname through the DNS block's default transport, and the
		// block's default is the proxied DoH entry: the lookup waits on
		// the connection it exists to make. PattN sets the field for
		// every TUN config, custom DNS or not.
		cfg["dns"] = singTunDefaultDNSBlock(dnsDetour)
		route["default_domain_resolver"] = map[string]any{"server": dnsBootstrapTag}
	}
	if tunOn {
		// The stack is a setting, and its default is the user-space one
		// for the reason recorded on tunStackDefault: the OS stack asks
		// Windows Firewall to allow the core, and when that never
		// happens the tunnel carries DNS but no TCP.
		//
		// Everything else the interface takes is a setting too, after
		// PattN's TunModeItem: an MTU a fragile link can lower, an
		// address pool a collision can be moved off, routes the
		// interface must leave alone, and an IPv6 address the OS gate
		// decides whether to ask for at all. An unset value renders
		// what NekoGo rendered before the field existed.
		tunIn := map[string]any{
			"type": "tun", "tag": "tun-in", "stack": normalizeTunStack(settings.TunStack),
			"interface_name": tunInterfaceName,
			"address":        tunAddressList(settings),
			"mtu":            tunEffectiveMTU(settings),
			"auto_route":     tunAutoRouteEnabled(settings),
			"strict_route":   settings.TunStrictRoute,
			// PattN's template also turns inbound `sniff` on. Not
			// here: `sniff` is a legacy inbound field, deprecated
			// in sing-box 1.11 and removed in 1.13 — with it the
			// official binary refuses the whole config at
			// startup (TestTunConfigPassesOfficialCheck). The
			// hijack above catches port 53, which needs no sniffing.
		}
		if len(settings.TunRouteExclude) > 0 {
			tunIn["route_exclude_address"] = settings.TunRouteExclude
		}
		cfg["inbounds"] = append(cfg["inbounds"].([]any), tunIn)
	}
	// Phase E: merge stored section overrides (route/dns/inbound/
	// experimental) over the rendered defaults before writing.
	if err := mergeCoreOverrides(cfg, settings.CoreOverrides, false); err != nil {
		return "", err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// tunAddress is the default TUN interface address, rendered when
// settings.tunAddress is unset. The guard that drops traffic addressed
// to the tunnel itself is derived from whatever address actually
// renders (tunSelfHostPrefixes), not from a second constant that would
// go stale the moment the interface moves.
const tunAddress = "172.19.0.1/24"

// tunInterfaceName names the Wintun adapter explicitly (PattN parity).
// Without it the adapter gets a driver-generated name, which makes it
// unidentifiable from the OS side — and the TUN traffic readout
// (tun_traffic.go) finds the adapter by this name. "nekogo_tun" rather
// than PattN's "singbox_tun" so two sing-box-based apps can run at once.
const tunInterfaceName = "nekogo_tun"

// tunMTU is the MTU rendered into the TUN inbound. Left out, sing-box
// defaults to 9000 (protocol/tun/inbound.go), which is far above the
// real path MTU of most Windows uplinks (PPPoE/DSL ~1492, WireGuard
// and mobile less): oversized packets are dropped or fragmented, so
// heavy pages (YouTube) stall while tiny ones (search) still load.
// 1350 leaves room for the usual tunnel overhead; Advanced -> Config ->
// Inbound still overrides it for unusual links.
const tunMTU = 1350

// tunStackDefault is the TUN network stack used when settings.tunStack
// is empty or unrecognized: "gvisor", PattN's default too
// (Global.TunStacks.First).
//
// "system" is not a default an app can pick silently. It terminates TCP
// inside the OS: sing-tun rewrites the app's SYN to come from the
// tunnel's peer address (172.19.0.2) into the engine's own listener on
// the tunnel address (172.19.0.1), so the handshake is a NEW INBOUND
// connection to the core process and Windows Firewall decides whether it
// happens. sing-tun tries to allow it (fixWindowsFirewall) and throws
// away the error, and on the machine this was traced on no such rule
// existed before or after an elevated connect: every DNS query through
// the tunnel answered in ~200ms while a TCP dial to the same host timed
// out, because UDP never leaves user space in that stack and TCP does.
// gVisor terminates TCP in user space as well, so it carries traffic
// with no firewall change at all - for the CPU cost the old comment
// worried about, which is the trade a working tunnel asks for.
//
// Settings still offers system and mixed for users who have allowed the
// core through the firewall; "mixed" is the same OS listener for TCP, so
// it inherits the same requirement.
const tunStackDefault = "gvisor"

// normalizeTunStack returns the canonical stack value: one of the
// engines' pool (tun_config.go), or tunStackDefault for empty/unknown
// input. Defensive on purpose: SaveSettings validates, but hand-edited
// and legacy configs (and backups predating the setting) flow through here.
func normalizeTunStack(stack string) string {
	v := strings.ToLower(strings.TrimSpace(stack))
	for _, o := range tunStackOptions {
		if v == o {
			return v
		}
	}
	return tunStackDefault
}

// validTunStack reports whether stack is an accepted settings.tunStack
// value. Empty is accepted: it means "use the default".
func validTunStack(stack string) bool {
	v := strings.ToLower(strings.TrimSpace(stack))
	if v == "" {
		return true
	}
	for _, o := range tunStackOptions {
		if v == o {
			return true
		}
	}
	return false
}

// inboundListenAddr resolves the local listen address: the stored
// value when valid, loopback otherwise (defensive — SaveSettings
// validates, but hand-edited or legacy configs flow through here).
func inboundListenAddr(s Settings) string {
	if addr, err := normalizeInboundAddress(s.InboundAddress); err == nil {
		return addr
	}
	return "127.0.0.1"
}

// dnsBootstrapTag names the detour-free fallback resolver: "local" (the
// OS resolver) when a configured server is named by hostname and has no
// proxy to ride, and plain UDP when TUN needs one that answers before
// the proxy is reachable. The OS resolver is preferred where it can be
// used — it sends no lookup to a third party the user never chose — but
// under TUN the system resolver is often the poisoned one the tunnel
// exists to avoid, so the bootstrap there is PattN's public IP.
const dnsBootstrapTag = "dns-bootstrap"

// singDNSBlock renders the sing-box dns block from the user-configured
// upstreams, plus the server tag route.default_domain_resolver must name (""
// when the block needs none). ok=false when neither field is set — no block
// at all, system-DNS behavior unchanged. With only one side set, it becomes
// the final resolver. Unsupported values are an error: the old silent
// fallback to a public DoH resolver sent every lookup to a third party the
// user never chose.
//
// detour is the route-final outbound these lookups ride ("" for a profile
// whose final outbound is a bare direct — sing-box rejects a detour to an
// empty direct outbound). detour is what makes a hostname resolver usable:
// without it the engine cannot look the name up and refuses to start the
// server ("missing domain resolver for domain server address"), so a
// detour-less hostname gets a domain_resolver bootstrap instead. And once the
// block lists more than one server, sing-box 1.14 requires
// route.default_domain_resolver before it will start at all — verified
// against both engines: sing-box 1.14.4 fails the check, the custom
// nekogo_core only warns and then fails the first lookup.
func singDNSBlock(s Settings, detour string) (map[string]any, string, bool, error) {
	remote := strings.TrimSpace(s.DnsRemote)
	direct := strings.TrimSpace(s.DnsDirect)
	if remote == "" && direct == "" {
		return nil, "", false, nil
	}
	var remoteEntry, directEntry map[string]any
	if remote != "" {
		entry, err := parseDNSAddr(remote)
		if err != nil {
			return nil, "", false, fmt.Errorf("Remote DNS: %w", err)
		}
		entry["tag"] = "dns-remote"
		if detour != "" {
			entry["detour"] = detour
		}
		remoteEntry = entry
	}
	if direct != "" {
		entry, err := parseDNSAddr(direct)
		if err != nil {
			return nil, "", false, fmt.Errorf("Direct DNS: %w", err)
		}
		entry["tag"] = "dns-direct"
		// Never a detour: this field means "look up directly", and a
		// resolver detouring to the bare direct outbound is rejected by
		// the engine.
		directEntry = entry
	}

	servers := []any{}
	final := ""
	if remoteEntry != nil {
		servers = append(servers, remoteEntry)
		final = "dns-remote"
	}
	if directEntry != nil {
		servers = append(servers, directEntry)
		if final == "" {
			final = "dns-direct"
		}
	}

	needsBootstrap := func(entry map[string]any) bool {
		if entry == nil {
			return false
		}
		if _, hasDetour := entry["detour"]; hasDetour {
			return false
		}
		return dnsServerIsDomain(entry)
	}

	// A bootstrap must answer without resolving anything itself: an IP
	// literal or a system/hosts-style resolver. A domain-named server is
	// never the bootstrap even when its detour makes it startable,
	// because route.default_domain_resolver pointing at a resolver that
	// dials through that same lookup is a cycle.
	isSelfResolving := func(entry map[string]any) bool {
		return entry != nil && !dnsServerIsDomain(entry)
	}
	boot := ""
	for _, entry := range []map[string]any{directEntry, remoteEntry} {
		if isSelfResolving(entry) {
			boot, _ = entry["tag"].(string)
			break
		}
	}
	if boot == "" && (needsBootstrap(remoteEntry) || needsBootstrap(directEntry) || len(servers) > 1) {
		servers = append(servers, map[string]any{"type": "local", "tag": dnsBootstrapTag})
		boot = dnsBootstrapTag
	}
	for _, entry := range []map[string]any{remoteEntry, directEntry} {
		if needsBootstrap(entry) {
			entry["domain_resolver"] = map[string]any{"server": boot}
		}
	}
	resolver := ""
	if len(servers) > 1 {
		resolver = boot
	}
	return map[string]any{"servers": servers, "final": final}, resolver, true, nil
}

// dnsDetourForOutbound picks the detour for the TUN default resolver:
// the "proxy" outbound when it is a real proxy, none when it is a bare
// direct outbound (a detour to an empty direct is rejected by the
// engine, and a direct-only profile wants direct lookups anyway).
func dnsDetourForOutbound(outbound map[string]any) string {
	if t, _ := outbound["type"].(string); t == "" || t == "direct" {
		return ""
	}
	return "proxy"
}

// singTunDefaultDNSBlock is the fallback resolver set for TUN mode when
// the user configured none. Two servers, after PattN: the proxied
// resolver answers everything the tunnel hijacks, and a detour-free one
// exists so the proxy's own hostname can be resolved without the proxy.
//
// A non-empty detour routes the lookup through the tunnel: without one
// the engine dials the resolver directly (DNS dialers only follow
// route.final when a detour names an outbound), which in TUN mode leaks
// every query outside the tunnel. That is right for the hijacked
// queries and wrong as the only entry in the block — dialing the proxy
// needs its address resolved, and a resolver that detours to that proxy
// cannot answer before the dial it depends on. PattN keeps
// direct-dns-1 / local-local, plain UDP to DomainPureIPDNSAddress.First()
// (= 8.8.8.8), for exactly this, and names it in default_domain_resolver.
func singTunDefaultDNSBlock(detour string) map[string]any {
	entry := defaultDNSEntry("remote")
	if detour != "" {
		entry["detour"] = detour
	}
	return map[string]any{
		"servers": []any{entry, tunDNSBootstrapEntry()},
		"final":   "remote",
	}
}

// tunDNSBootstrapEntry is the detour-free entry TUN mode keeps beside the
// proxied resolver, so the proxy's own hostname can be resolved before
// the proxy is reachable. PattN's direct-dns-1 / local-local, plain UDP
// to Global.DomainPureIPDNSAddress.First(). An IP address, so resolving
// it needs no further lookup.
func tunDNSBootstrapEntry() map[string]any {
	return map[string]any{"type": "udp", "tag": dnsBootstrapTag, "server": tunDNSBootstrapAddress}
}

// tunDNSBootstrapAddress is the bootstrap resolver's address.
const tunDNSBootstrapAddress = "8.8.8.8"

// parseDNSAddr converts a DNS server value into the sing-box 1.14 typed
// server object (without a tag). Plain text is the contract: a scheme URL
// (https:// tls:// tcp:// udp:// quic://) with an optional port and path, a
// bare IP, a bare hostname (UDP port 53), the word "local" for the system
// resolver, or — for power users — the whole sing-box JSON server object.
// Nothing requires JSON. A port always goes to server_port: sing-box
// re-parses "server" as ONE address, so "1.1.1.1:8443" becomes a hostname
// it can never look up and the engine refuses to start.
func parseDNSAddr(value string) (map[string]any, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil, fmt.Errorf("empty DNS server")
	}
	if strings.HasPrefix(v, "{") {
		return parseDNSServerJSON(v)
	}
	if strings.ContainsAny(v, " \t\r\n") {
		return nil, fmt.Errorf("invalid DNS server %q: one URL, IP or hostname without spaces", value)
	}
	if strings.EqualFold(v, "local") || strings.EqualFold(v, "localhost") {
		return map[string]any{"type": "local"}, nil
	}
	scheme, rest := "udp", v
	if idx := strings.Index(v, "://"); idx >= 0 {
		scheme, rest = strings.ToLower(v[:idx]), v[idx+3:]
	}
	authority, path := rest, ""
	if slash := strings.Index(rest, "/"); slash >= 0 {
		authority, path = rest[:slash], rest[slash:]
	}
	switch scheme {
	case "https", "tls", "tcp", "udp", "quic":
	case "":
		return nil, fmt.Errorf("invalid DNS server %q: no scheme before \"://\"", value)
	default:
		return nil, fmt.Errorf("invalid DNS server %q: unsupported scheme %q (use https://, tls://, tcp://, udp://, quic://, an IP or \"local\")", value, scheme)
	}
	server, port, err := splitDNSServerAddr(authority)
	if err != nil {
		return nil, fmt.Errorf("invalid DNS server %q: %w", value, err)
	}
	entry := map[string]any{"type": scheme, "server": server}
	if port != 0 {
		entry["server_port"] = int(port)
	}
	// https.go:91 and quic/http3.go:88 default the path to /dns-query; a
	// path on tcp/udp/tls would be dropped by the engine, so drop it here.
	if path != "" && (scheme == "https" || scheme == "quic") {
		entry["path"] = path
	}
	return entry, nil
}

// splitDNSServerAddr parses a DNS server authority into host and port.
// IPv6 needs its brackets ([::1]:53); bracketless ::1 is the whole
// address and carries no port.
func splitDNSServerAddr(authority string) (string, uint16, error) {
	host, portText := authority, ""
	switch {
	case strings.HasPrefix(authority, "["):
		end := strings.Index(authority, "]")
		if end < 0 {
			return "", 0, fmt.Errorf("unbalanced [IPv6] address")
		}
		host = authority[1:end]
		if tail := authority[end+1:]; tail != "" {
			if !strings.HasPrefix(tail, ":") {
				return "", 0, fmt.Errorf("unexpected text after the [IPv6] address")
			}
			portText = tail[1:]
		}
	case strings.Count(authority, ":") > 1:
		host = authority
	case strings.Contains(authority, ":"):
		before, after, _ := strings.Cut(authority, ":")
		host, portText = before, after
	}
	if host == "" {
		return "", 0, fmt.Errorf("empty host")
	}
	if net.ParseIP(host) == nil && !isDNSHostName(host) {
		return "", 0, fmt.Errorf("%q is neither an IP address nor a hostname", host)
	}
	if portText == "" {
		return host, 0, nil
	}
	n, err := strconv.Atoi(portText)
	if err != nil || n < 1 || n > 65535 {
		return "", 0, fmt.Errorf("invalid port %q", portText)
	}
	return host, uint16(n), nil
}

// isDNSHostName reports whether host is a dotted name the engine can look
// up: letters, digits, hyphen and dot, 1-63 bytes per label, 253 in all,
// labels not starting or ending with a hyphen. Requiring a dot keeps
// one-word typos out of a value that would only fail at engine start.
func isDNSHostName(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			plain := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
			if c == '-' {
				if i == 0 || i == len(label)-1 {
					return false
				}
				continue
			}
			if !plain {
				return false
			}
		}
	}
	return true
}

// parseDNSServerJSON keeps a pasted sing-box server object working for
// users who already write one; the fields pass through untouched and only
// the shape is checked, so a broken object fails at save, not at start.
func parseDNSServerJSON(v string) (map[string]any, error) {
	var entry map[string]any
	if err := json.Unmarshal([]byte(v), &entry); err != nil {
		return nil, fmt.Errorf("invalid DNS server JSON: %w", err)
	}
	kind, _ := entry["type"].(string)
	switch kind {
	case "":
		return nil, fmt.Errorf(`invalid DNS server JSON: missing "type"`)
	case "https", "tls", "tcp", "udp", "quic", "h3":
		server, _ := entry["server"].(string)
		if strings.TrimSpace(server) == "" {
			return nil, fmt.Errorf("invalid DNS server JSON: type %q needs a \"server\"", kind)
		}
		if net.ParseIP(server) == nil && !isDNSHostName(server) {
			return nil, fmt.Errorf("invalid DNS server JSON: %q is neither an IP address nor a hostname", server)
		}
	case "local", "localhost", "hosts", "fakeip", "dhcp", "mdns", "tailscale":
	default:
		return nil, fmt.Errorf("invalid DNS server JSON: unsupported type %q", kind)
	}
	return entry, nil
}

// dnsServerIsDomain reports whether a parsed entry names a hostname rather
// than an IP literal — the case sing-box will only start when something
// else can resolve that name (a detour, or a domain_resolver).
func dnsServerIsDomain(entry map[string]any) bool {
	if entry == nil {
		return false
	}
	server, _ := entry["server"].(string)
	return server != "" && net.ParseIP(server) == nil
}

// defaultDNSEntry returns the hardcoded default DoH resolver (8.8.8.8)
// in the sing-box 1.14 typed format, tagged with the given tag.
func defaultDNSEntry(tag string) map[string]any {
	return map[string]any{"type": "https", "server": "8.8.8.8", "path": "/dns-query", "tag": tag}
}

// chainSingBoxProxy wraps the resolved "proxy" outbound with one SOCKS
// outbound per active external chain (config order, nested outward):
// the origin is retagged "proxy-origin" and each link detours to the
// next, so traffic flows proxy -> ext0 -> ext1 -> origin. With no
// chains the list is the plain [proxy, direct, block].
func chainSingBoxProxy(outbound map[string]any) []any {
	direct := map[string]any{"tag": "direct", "type": "direct"}
	block := map[string]any{"tag": "block", "type": "block"}
	chains := chainsForTag("proxy")
	if len(chains) == 0 {
		return []any{outbound, direct, block}
	}
	outbound["tag"] = "proxy-origin"
	out := make([]any, 0, len(chains)+3)
	for i, c := range chains {
		// The first link keeps the route-final "proxy" tag; later
		// links take numbered tags referenced by the previous detour.
		tag := "proxy"
		if i > 0 {
			tag = fmt.Sprintf("proxy-chain-%d", i)
		}
		next := "proxy-origin"
		if i+1 < len(chains) {
			next = fmt.Sprintf("proxy-chain-%d", i+1)
		}
		out = append(out, map[string]any{
			"tag": tag, "type": "socks",
			"server": "127.0.0.1", "server_port": c.port,
			"version": "5", "detour": next,
		})
	}
	out = append(out, outbound, direct, block)
	return out
}

// chainSingBoxEndpoint is the endpoint variant of chainSingBoxProxy:
// sing-box endpoints live in the top-level "endpoints" array rather than
// "outbounds", but their tags are still valid detour/route targets. Only
// the chain SOCKS links stay in outbounds; the endpoint itself is retagged
// "proxy-origin" and returned in the endpoints slice.
func chainSingBoxEndpoint(endpoint map[string]any) (outbounds []any, endpoints []any) {
	direct := map[string]any{"tag": "direct", "type": "direct"}
	block := map[string]any{"tag": "block", "type": "block"}
	chains := chainsForTag("proxy")
	if len(chains) == 0 {
		return []any{direct, block}, []any{endpoint}
	}
	endpoint["tag"] = "proxy-origin"
	out := make([]any, 0, len(chains)+2)
	for i, c := range chains {
		tag := "proxy"
		if i > 0 {
			tag = fmt.Sprintf("proxy-chain-%d", i)
		}
		next := "proxy-origin"
		if i+1 < len(chains) {
			next = fmt.Sprintf("proxy-chain-%d", i+1)
		}
		out = append(out, map[string]any{
			"tag": tag, "type": "socks",
			"server": "127.0.0.1", "server_port": c.port,
			"version": "5", "detour": next,
		})
	}
	out = append(out, direct, block)
	return out, []any{endpoint}
}

// profileFingerprint resolves the effective uTLS fingerprint: the new
// TLSFingerprint preset wins; empty/"none" keeps the legacy
// Fingerprint field (default chrome). Normalized to lowercase — both
// cores match fingerprints case-sensitively (see fingerprint.go).
func profileFingerprint(p *Profile) string {
	return effectiveFingerprintValue(p)
}

// addProxyAuth renders the SOCKS/HTTP credential that parseSocks packs into
// IDOrPassword as "user:pass" (and buildSocksLink splits back out on
// export). A credential-less entry stores just the username. Without this
// the outbound dials unauthenticated and the server refuses the connection.
func addProxyAuth(out map[string]any, cred string) {
	cred = strings.TrimSpace(cred)
	if cred == "" {
		return
	}
	if user, pass, ok := strings.Cut(cred, ":"); ok {
		out["username"] = user
		out["password"] = pass
		return
	}
	out["username"] = cred
}

// mapProfileToSingBoxOutbound converts common protocols to sing-box
// outbound objects. Unknown protocols fall back to RawOutbound handling
// by the caller.
func mapProfileToSingBoxOutbound(p *Profile) (map[string]any, error) {
	if err := validateFragment(p); err != nil {
		return nil, err
	}
	base := map[string]any{
		"tag": "proxy", "server": p.Address, "server_port": p.Port,
	}
	switch p.Protocol {
	case "shadowsocks":
		base["type"] = "shadowsocks"
		base["method"] = valueOr(p.Method, "aes-256-gcm")
		base["password"] = p.IDOrPassword
	case "vmess":
		base["type"] = "vmess"
		base["uuid"] = p.IDOrPassword
		base["alter_id"] = p.AlterID
		base["security"] = vmessSecuritySingBox(p.Security)
	case "vless":
		base["type"] = "vless"
		base["uuid"] = p.IDOrPassword
		if p.Flow != "" {
			base["flow"] = p.Flow
		}
	case "trojan":
		base["type"] = "trojan"
		base["password"] = p.IDOrPassword
	case "socks":
		base["type"] = "socks"
		base["version"] = "5"
		addProxyAuth(base, p.IDOrPassword)
	case "http":
		base["type"] = "http"
		addProxyAuth(base, p.IDOrPassword)
	case "wireguard":
		// Native WireGuard profiles render through BuildSingBoxConfig's
		// endpoint path (singBoxWireGuardEndpoint); the legacy outbound
		// schema was removed from current sing-box builds.
		return nil, fmt.Errorf("wireguard profiles render as sing-box endpoints")
	case "aether":
		// Aether engine (PattNG parity): the profile's outbound is a
		// SOCKS connection to the engine's dialed listener. A throwaway
		// probe pins its own engine port on the profile; otherwise the
		// live published port is used (CoreManager.Start guarantees it
		// before this renders), and with no engine at all the default
		// engine port is rendered, like PattNG's config export dials the
		// settings' Aether listen port.
		port := aetherDefaultCommandPort
		if p.AetherEnginePort > 0 {
			port = p.AetherEnginePort
		} else if pCurr, ok := currentAetherActivePort(); ok {
			port = pCurr
		}
		base["type"] = "socks"
		base["server"] = aetherLoopback
		base["server_port"] = port
		base["version"] = "5"
	default:
		return nil, fmt.Errorf("protocol %q needs RawOutbound JSON for sing-box", p.Protocol)
	}
	// RealityEnabled is part of this gate because sing-box nests reality
	// inside tls: leaving it out rendered a REALITY profile as plaintext
	// vless, while the xray, mihomo and fingerprint paths (which all list
	// it) connected fine with the same profile.
	if p.TLS || p.RealityEnabled || p.Protocol == "trojan" || p.Protocol == "vless" && p.Flow != "" {
		if err := validateFingerprint(p); err != nil {
			return nil, err
		}
		tls := map[string]any{
			"enabled": true, "server_name": valueOr(p.ServerName, p.Address),
			"insecure": p.AllowInsecure,
		}
		// xray's "unsafe" means "no uTLS"; sing-box has no such preset,
		// so omit the utls block and let the Go TLS stack send its own
		// ClientHello (the same effect).
		if fp := profileFingerprint(p); fp != "unsafe" {
			tls["utls"] = map[string]any{"enabled": true, "fingerprint": fp}
		}
		// TLS hello fragmentation (sing-box OutboundTLSOptions
		// fragment). Length/interval knobs have no sing-box outbound
		// equivalent and are xray-only (see buildXrayFragment).
		if frag := strings.ToLower(strings.TrimSpace(p.TLSFragment)); frag != "" && frag != "off" {
			tls["fragment"] = true
		} else if _, _, _, _, hasFragment, _ := parseFinalMaskParam(p.FinalMask); hasFragment {
			tls["fragment"] = true
		}
		if list := alpnList(p.ALPN); len(list) > 0 {
			tls["alpn"] = list
		}
		if p.RealityEnabled {
			tls["reality"] = map[string]any{
				"enabled": true, "public_key": p.RealityPubKey, "short_id": p.RealityShortID,
			}
		}
		base["tls"] = tls
	}
	if p.Network != "" && p.Network != "tcp" {
		t := map[string]any{"type": p.Network}
		switch p.Network {
		case "ws":
			t["path"] = valueOr(normalizeTransportPath("ws", p.Path), "/")
			if p.Host != "" {
				t["headers"] = map[string]any{"Host": p.Host}
			}
		case "grpc":
			t["service_name"] = valueOr(p.Path, "TunService")
		case "xhttp":
			t["path"] = valueOr(normalizeTransportPath("xhttp", p.Path), "/")
			if p.Host != "" {
				t["host"] = p.Host
			}
			if mode := strings.TrimSpace(p.XHTTPMode); mode != "" {
				t["mode"] = mode
			}
			if err := applySingBoxXHTTPExtra(t, p.XHTTPExtra); err != nil {
				return nil, err
			}
		case "http", "httpupgrade":
			// Both carry the vhost path/host; the renderer used to drop
			// them, so the handshake went to "/" without a Host header.
			t["path"] = valueOr(normalizeTransportPath(p.Network, p.Path), "/")
			if p.Host != "" {
				t["host"] = p.Host
			}
		case "quic":
			// No knobs the profile carries; the engine defaults apply.
		default:
			return nil, fmt.Errorf("network %q is not supported by the sing-box core — use tcp, ws, grpc, xhttp, http, httpupgrade, quic or rawOutbound JSON", p.Network)
		}
		base["transport"] = t
	}
	// Mux (connection multiplexing): omitted when disabled; invalid
	// options fail here instead of at core startup.
	if mux, err := muxBlockSingBox(p); err != nil {
		return nil, err
	} else if mux != nil {
		base["multiplex"] = mux
	}
	return base, nil
}

// xhttpExtraSingBoxKeys maps Xray's `extra` object keys onto sing-box's
// snake_case xhttp options. Only keys sing-box models are copied;
// PattNG's `+`-prefixed marker keys are ignored by Xray too, so they are
// dropped rather than rejected.
var xhttpExtraSingBoxKeys = map[string]string{
	"xPaddingBytes":        "x_padding_bytes",
	"noGRPCHeader":         "no_grpc_header",
	"noSSEHeader":          "no_sse_header",
	"scMaxEachPostBytes":   "sc_max_each_post_bytes",
	"scMinPostsIntervalMs": "sc_min_posts_interval_ms",
	"scMaxBufferedPosts":   "sc_max_buffered_posts",
	"scStreamUpServerSecs": "sc_stream_up_server_secs",
	"serverMaxHeaderBytes": "server_max_header_bytes",
	"xPaddingObfsMode":     "x_padding_obfs_mode",
	"xPaddingKey":          "x_padding_key",
	"xPaddingHeader":       "x_padding_header",
	"xPaddingPlacement":    "x_padding_placement",
	"xPaddingMethod":       "x_padding_method",
	"uplinkHTTPMethod":     "uplink_http_method",
}

// applySingBoxXHTTPExtra copies the sing-box-known keys from a raw Xray
// `extra` JSON object into the transport map. The F&F configs run on
// Xray (finalmask), so this mainly serves spoof xhttp profiles whose
// transport is the sing-box engine.
func applySingBoxXHTTPExtra(t map[string]any, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return fmt.Errorf("invalid xhttp extra JSON: %w", err)
	}
	for k, v := range obj {
		if dst, ok := xhttpExtraSingBoxKeys[k]; ok {
			t[dst] = v
		}
	}
	return nil
}

func valueOr(v, d string) string {
	if v != "" {
		return v
	}
	return d
}

// vmessSecuritySingBox folds a profile's vmess cipher onto the value the
// sing-box engine accepts. option/vmess.go declares the field as an
// enum — auto, none, zero, aes-128-cfb, aes-128-gcm,
// chacha20-poly1305 — and matches it case-sensitively with no fallback,
// so any other spelling fails config load and the profile cannot connect
// at all. import.go stores a link's scy= verbatim and legacy panels keep
// publishing the old names (v2rayN writes chacha20-ietf-poly1305), so
// the aliases are folded here. What is left over takes Xray's own answer
// for an unknown cipher — auto — because a cipher the core does not have
// is still a working tunnel with a different cipher, while handing the
// value through would be no tunnel at all.
func vmessSecuritySingBox(v string) string {
	folded := strings.ToLower(strings.TrimSpace(v))
	for _, sep := range []string{" ", "-", "_", "\t"} {
		folded = strings.ReplaceAll(folded, sep, "")
	}
	switch folded {
	case "", "auto":
		return "auto"
	case "none":
		return "none"
	case "zero":
		return "zero"
	case "aes128cfb", "idaes128cfb":
		return "aes-128-cfb"
	case "aes128gcm", "idaes128gcm":
		return "aes-128-gcm"
	case "chacha20poly1305", "chacha20ietfpoly1305", "ietfchacha20poly1305":
		return "chacha20-poly1305"
	default:
		return "auto"
	}
}

// alpnList splits a link's comma-separated ALPN value into the protocol
// list both engines expect. Rendering the raw string as one element
// ("h2,http/1.1") meant nothing ever negotiated.
func alpnList(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
