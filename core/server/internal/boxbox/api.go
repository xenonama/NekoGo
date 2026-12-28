package boxbox

import (
	"context"
	"fmt"
	"time"
)

// closeBox is the Box.Close implementation, isolated so tests can pin the
// wait behavior of CloseWithTimeout with a blocking closer.
var closeBox = func(b *Box) error { return b.Close() }

// CloseWithTimeout cancels the box and waits for Close to finish completely.
// d only bounds how long Close may take before a warning is logged: returning
// while Close is still running lets the caller (Stop RPC, SIGTERM handler,
// GUI teardown) exit or kill the process while inbounds such as TUN are still
// being torn down, leaving stale adapters and routes behind for the next
// connect. Callers depend on Close being complete when this returns.
func (s *Box) CloseWithTimeout(cancel context.CancelFunc, d time.Duration, logFunc func(v ...any)) {
	start := time.Now()
	t := time.NewTimer(d)
	defer t.Stop()
	done := make(chan struct{})

	printCloseTime := func() {
		logFunc("[Info] sing-box closed in", fmt.Sprintf("%d ms", time.Since(start).Milliseconds()))
	}

	go func(cancel context.CancelFunc, box *Box) {
		if cancel != nil {
			cancel()
		}
		_ = closeBox(box)
		close(done)
	}(cancel, s)

	select {
	case <-t.C:
		logFunc("[Warning] sing-box close takes longer than expected; waiting for it to finish.")
		<-done
	case <-done:
	}
	printCloseTime()
}
