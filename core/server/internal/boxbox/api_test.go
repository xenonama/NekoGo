package boxbox

import (
	"sync/atomic"
	"testing"
	"time"
)

// TestCloseWithTimeoutWaitsForCompleteClose pins the TUN reconnect fix:
// the close timeout is only a warning threshold, never an early return.
// Callers (Stop RPC, SIGTERM shutdown, Start race cleanup) must not be
// told the box is closed while Close is still tearing down inbounds such
// as TUN.
func TestCloseWithTimeoutWaitsForCompleteClose(t *testing.T) {
	orig := closeBox
	t.Cleanup(func() { closeBox = orig })

	started := make(chan struct{})
	release := make(chan struct{})
	var closed atomic.Bool
	closeBox = func(*Box) error {
		close(started)
		<-release
		closed.Store(true)
		return nil
	}

	var cancelled atomic.Bool
	cancel := func() { cancelled.Store(true) }
	logged := make(chan string, 4)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		(&Box{}).CloseWithTimeout(cancel, 20*time.Millisecond, func(v ...any) {
			logged <- "warning"
		})
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Close was not started")
	}
	// Well past the 20ms warning threshold: CloseWithTimeout must still be
	// blocked on Close and must have logged the slow-close warning.
	select {
	case <-returned:
		t.Fatal("CloseWithTimeout returned before Close completed")
	case <-time.After(120 * time.Millisecond):
	}
	select {
	case <-logged:
	default:
		t.Fatal("slow close did not log a warning")
	}
	if !cancelled.Load() {
		t.Fatal("cancel was not called")
	}
	if closed.Load() {
		t.Fatal("Close completed before release; rig is wrong")
	}

	close(release)
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("CloseWithTimeout did not return after Close completed")
	}
	if !closed.Load() {
		t.Fatal("CloseWithTimeout returned before Close set completion")
	}
}

// TestCloseWithTimeoutNilCancel makes sure a missing cancel func is only
// skipped, not panicked on, matching the old nil-guarded callers.
func TestCloseWithTimeoutNilCancel(t *testing.T) {
	orig := closeBox
	t.Cleanup(func() { closeBox = orig })
	closeBox = func(*Box) error { return nil }
	(&Box{}).CloseWithTimeout(nil, time.Second, func(...any) {})
}
