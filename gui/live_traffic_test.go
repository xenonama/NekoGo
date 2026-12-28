package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Live traffic is a wire-contract timing chain: the Rust spoof engine emits
// cumulative [STATS] snapshots, the store polls getStats(), and the Home card
// + traffic panels render the shared series. A slow Rust cadence or a 1s
// frontend poll makes the readout visibly jump, so guard the cadence and the
// shared-series wiring together.
func TestLiveTrafficCadenceAndSmoothingWiring(t *testing.T) {
	rustSrc, err := os.ReadFile("../sni spoofing/cli/src/main.rs")
	if err != nil {
		t.Skipf("spoof engine source unavailable: %v", err)
	}
	interval := intConst(t, string(rustSrc), "STATS_INTERVAL_MS")
	tick := intConst(t, string(rustSrc), "STATS_TICK_MS")
	if interval <= 0 || tick <= 0 {
		t.Fatalf("Rust stats cadence constants invalid: interval=%d tick=%d", interval, tick)
	}
	if interval > 250 {
		t.Errorf("Rust [STATS] interval = %dms, want <= 250ms (host polls at 4Hz)", interval)
	}
	if interval%tick != 0 {
		t.Errorf("Rust [STATS] interval %dms is not aligned with its %dms sleep slice", interval, tick)
	}

	store := readFrontendSrc(t, "stores/connection.ts")
	pollMs := intConst(t, store, "trafficPollMs")
	if pollMs <= 0 || pollMs > 250 {
		t.Errorf("trafficPollMs = %d, want 1..250ms for smooth live traffic", pollMs)
	}
	if got := intConst(t, store, "MAX_LIVE_SAMPLES"); got != 240 {
		t.Errorf("MAX_LIVE_SAMPLES = %d, want 240 (4Hz for 60s)", got)
	}
	for _, want := range []string{
		"trafficTimer = window.setInterval",
		"window.clearInterval(trafficTimer)",
		"requestAnimationFrame",
		"Math.exp(-dt / 0.3)",
		"displayTickMs = 1000",
		"downRateDisplay",
		"upRateDisplay",
	} {
		if !strings.Contains(store, want) {
			t.Errorf("connection.ts lacks live-traffic wiring %q", want)
		}
	}

	// The store, not the view, owns resetting the shared series: a Home
	// remount (tab switch back) used to call resetLiveTraffic immediately
	// and wipe the live traffic history/rates.
	if !strings.Contains(store, "resetLiveTraffic()") {
		t.Error("connection.ts does not reset live traffic on real connection transitions")
	}

	card := readFrontendSrc(t, "components/ConnectionCard.vue")
	if strings.Contains(card, "resetLiveTraffic") {
		t.Error("ConnectionCard.vue still resets live traffic on mount/tab switch")
	}
	if !strings.Contains(card, "const MAX_SAMPLES = 240") {
		t.Error("ConnectionCard.vue sparkline window does not match the 240-sample store series")
	}
	if !strings.Contains(card, "connection.downRateDisplay") || !strings.Contains(card, "connection.upRateDisplay") {
		t.Error("ConnectionCard.vue text readouts do not use the slow display rates")
	}
	if !strings.Contains(card, "connection.downSamples") || !strings.Contains(card, "connection.upSamples") {
		t.Error("ConnectionCard.vue sparkline does not use the shared fast sample series")
	}
	if !strings.Contains(card, "stallTicks.value >= 8") {
		t.Error("ConnectionCard.vue stall threshold still assumes 1s ticks instead of 4Hz samples")
	}
	if strings.Contains(card, "const MAX_SAMPLES = 60") {
		t.Error("ConnectionCard.vue still clips the 4Hz series to a 60-sample (15s) window")
	}

	stats := readFrontendSrc(t, "components/TrafficStats.vue")
	if !strings.Contains(stats, "connection.downRateDisplay") || !strings.Contains(stats, "connection.upRateDisplay") {
		t.Error("TrafficStats.vue does not use the store's slow display rates")
	}
	for _, fast := range []string{
		"connection.downRate >",
		"connection.upRate >",
		"formatRate(connection.downRate)",
		"formatRate(connection.upRate)",
	} {
		if strings.Contains(stats, fast) {
			t.Errorf("TrafficStats.vue still animates its text with the fast rAF-eased rate %q", fast)
		}
	}
	if strings.Contains(stats, "connection.stats.downlink ?? 0") {
		t.Error("TrafficStats.vue still treats each 4Hz counter delta as a one-second byte rate")
	}

	chart := readFrontendSrc(t, "components/TrafficChart.vue")
	for _, want := range []string{
		"const MAX_SAMPLES = 240",
		"connection.downSamples",
		"connection.upSamples",
		"connection.downRate",
		"connection.upRate",
	} {
		if !strings.Contains(chart, want) {
			t.Errorf("TrafficChart.vue lacks shared 4Hz series wiring %q", want)
		}
	}
}

func intConst(t *testing.T, src, name string) int {
	t.Helper()
	re := regexp.MustCompile(`(?m)^\s*const\s+` + regexp.QuoteMeta(name) + `(?:\s*:\s*\w+)?\s*=\s*(\d+)\s*;?\s*$`)
	m := re.FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("source declares no %s integer constant", name)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("%s value %q is not an integer: %v", name, m[1], err)
	}
	return n
}
