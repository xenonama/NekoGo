package main

import (
	"context"
	"net"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apache/thrift/lib/go/thrift"

	gen "nekogo/thriftgen"
)

// fakeStopCoreService implements just enough of LibcoreService to hold
// the Stop RPC open while the test observes whether the GUI kills the
// core process too early. Embedding the generated interface supplies the
// unused methods.
type fakeStopCoreService struct {
	gen.LibcoreService
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (f *fakeStopCoreService) Stop(ctx context.Context, _ *gen.EmptyReq) (*gen.ErrorResp, error) {
	f.calls.Add(1)
	select {
	case <-f.entered:
	default:
		close(f.entered)
	}
	select {
	case <-f.release:
		return &gen.ErrorResp{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func startFakeStopCore(t *testing.T, handler gen.LibcoreService) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr()
	transport := thrift.NewTServerSocketFromFactoryTimeout(
		func(net.Addr) (net.Listener, error) { return ln, nil }, addr, 0)
	protoFact := thrift.NewTBinaryProtocolFactoryConf(&thrift.TConfiguration{})
	srv := thrift.NewTSimpleServer4(
		gen.NewLibcoreServiceProcessor(handler),
		transport,
		thrift.NewTBufferedTransportFactory(8192),
		protoFact,
	)
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() {
		_ = srv.Stop()
		_ = ln.Close()
	})
	return addr.String()
}

// TestSingBoxStopWaitsForCoreTeardownBeforeKill reproduces the TUN
// Reconnect race: Stop used to time out its unload RPC after 5s, hard-kill
// the core, and return while the old core was still closing its TUN
// adapter, so the immediate reconnect raced stale adapter/routes. Stop must
// leave the process alive until the core's Stop RPC (which only replies
// after Box.Close completes) returns, and only then terminate and reap it.
func TestSingBoxStopWaitsForCoreTeardownBeforeKill(t *testing.T) {
	handler := &fakeStopCoreService{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	addr := startFakeStopCore(t, handler)

	bin, pidFile := lingerHelperBinary(t)
	cmd := exec.Command(bin)
	setHideWindow(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper child: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	pid := waitHelperPID(t, pidFile, 5*time.Second)

	trans, client, err := dialRPCAddr(addr)
	if err != nil {
		t.Fatalf("dial fake core: %v", err)
	}
	done := make(chan struct{})
	m := NewSingBoxManager("", make(chan LogEntry, 64))
	m.mu.Lock()
	m.cmd = cmd
	m.running = true
	m.addr = addr
	m.client = client
	m.trans = trans
	m.childDone = done
	m.mu.Unlock()
	go func() {
		defer close(done)
		m.watchChild(cmd, nil)
	}()

	stopDone := make(chan error, 1)
	go func() { stopDone <- m.Stop() }()

	select {
	case <-handler.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop RPC was not sent to the core")
	}
	// Core teardown is still in progress: Stop must neither return nor
	// kill the process yet.
	select {
	case err := <-stopDone:
		t.Fatalf("Stop returned while core teardown was still running (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
	}
	if processGone(pid) {
		t.Fatal("core process was killed before its Stop RPC completed")
	}

	close(handler.release)
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after core teardown finished")
	}
	if got := handler.calls.Load(); got != 1 {
		t.Fatalf("Stop RPC calls = %d, want 1", got)
	}
	if m.IsRunning() {
		t.Fatal("manager reports running after Stop")
	}
	if !processGone(pid) {
		t.Fatal("core process still alive when Stop returned")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("childDone was not closed after Stop")
	}
}

// TestStopAetherBranchClearsTunSession: the aether-aware early return in
// CoreManager.Stop must clear tunActive like the normal tail does, or the
// next connect's stats think a dead TUN session is still active.
func TestStopAetherBranchClearsTunSession(t *testing.T) {
	logCh := make(chan LogEntry, 16)
	m := &CoreManager{
		singboxMgr:   NewSingBoxManager("", logCh),
		activeCore:   CoreSingBox,
		running:      true,
		aetherActive: true,
		tunActive:    true,
		activeID:     "p",
	}
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	m.mu.Lock()
	tun := m.tunActive
	running := m.running
	m.mu.Unlock()
	if tun {
		t.Fatal("aether Stop branch left tunActive set")
	}
	if running {
		t.Fatal("aether Stop branch left running set")
	}
}
