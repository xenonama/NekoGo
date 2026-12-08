package main

import (
	"runtime"
	"testing"
	"time"
)

// TestVersionQueryDrainsPipeAfterExit: a version command can leave the
// write end of stdout open after the process is gone (a console child of
// this GUI-subsystem exe does exactly that). Output() used to sit on the
// pipe until the context killed a process that had already exited, so
// every About row read "unknown". A grandchild that keeps stdout open for
// half a minute stands in for that stray handle: the banner must come back
// after versionQueryDrain, not when the grandchild finally exits.
func TestVersionQueryDrainsPipeAfterExit(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("cmd.exe/start is Windows-only")
	}
	start := time.Now()
	got := runVersionQuery("cmd.exe", "/c", "echo version-banner 1.2.3 & start /b ping -n 30 127.0.0.1")
	elapsed := time.Since(start)
	if got != "version-banner 1.2.3" {
		t.Fatalf("banner = %q, want the first stdout line", got)
	}
	if elapsed > versionQueryTimeout/2 {
		t.Fatalf("probe took %v; WaitDelay should have closed the pipe once the process exited", elapsed)
	}
}

// TestVersionQueryReadsBannerOnNonZeroExit: a core that prints its version
// and then exits non-zero still answered the question, so the line is
// returned instead of being thrown away with the exit status.
func TestVersionQueryReadsBannerOnNonZeroExit(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("cmd.exe is Windows-only")
	}
	if got := runVersionQuery("cmd.exe", "/c", "echo version-banner 4.5.6 & exit /b 1"); got != "version-banner 4.5.6" {
		t.Fatalf("banner = %q, want it read despite the non-zero exit", got)
	}
}
