package main

// Pinned log lines: the SNI-spoof connect summary and the Aether connect
// summary must survive Console Clear, the configured line limit, ring
// eviction and memory trims. These tests pin both the backend retention
// contract and the frontend filters that consume it.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogEntryPinnedJSONField(t *testing.T) {
	plain, err := json.Marshal(LogEntry{ID: 1, Level: "info", Source: "gui", Message: "x", Time: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "pinned") {
		t.Fatalf("unpinned LogEntry JSON = %s, want pinned omitted", plain)
	}
	pinned, err := json.Marshal(LogEntry{ID: 2, Level: "info", Source: "spoof", Message: "y", Time: "t", Pinned: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pinned), `"pinned":true`) {
		t.Fatalf("pinned LogEntry JSON = %s, want pinned:true", pinned)
	}
}

func TestSpoofConnectedLogIsPinned(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := NewApp(store, make(chan LogEntry, 8))
	a.spoofMgr.mu.Lock()
	a.spoofMgr.running = true
	a.spoofMgr.endpointIP = "104.19.0.1"
	a.spoofMgr.endpointSNI = "www.speedtest.net"
	a.spoofMgr.mu.Unlock()
	a.logSpoofConnected()

	hist := a.LogHistory()
	if len(hist) != 1 {
		t.Fatalf("log history = %+v, want one spoof connected line", hist)
	}
	got := hist[0]
	if !got.Pinned || got.Source != "spoof" || got.Level != "info" ||
		got.Message != "SNI spoofing connected with sni: www.speedtest.net ip: 104.19.0.1" {
		t.Fatalf("spoof connected entry = %+v, want pinned spoof/info summary", got)
	}
}

func TestAetherConnectSummaryIsPinned(t *testing.T) {
	src := readLocalSrc(t, "aether_manager.go")
	if !strings.Contains(src, `m.logPinned("info", "Aether connect: "`) {
		t.Fatal("Aether connect summary is not emitted with logPinned")
	}
	ch := make(chan LogEntry, 2)
	m := &AetherManager{logCh: ch, source: "aether"}
	m.logPinned("info", "Aether connect: test")
	select {
	case e := <-ch:
		if !e.Pinned || e.Source != "aether" || e.Message != "Aether connect: test" {
			t.Fatalf("pinned aether entry = %+v, want pinned aether summary", e)
		}
	case <-time.After(time.Second):
		t.Fatal("AetherManager.logPinned did not deliver an entry")
	}
	// Ordinary engine lines stay unpinned.
	m.log("info", "ordinary")
	if e := <-ch; e.Pinned {
		t.Fatalf("ordinary Aether log line was pinned: %+v", e)
	}
}

func TestPinnedLogsSurviveLimitEvictionAndTrim(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := NewApp(store, make(chan LogEntry, 8))
	a.emitLogPinned("spoof", "info", "pinned-summary")
	for i := 0; i < defaultLogBufferCap+25; i++ {
		a.emitLog("gui", "info", "filler")
	}

	hist := a.LogHistory()
	if len(hist) > defaultLogBufferCap+1 {
		t.Fatalf("ring size = %d, want at most %d (cap + pinned)", len(hist), defaultLogBufferCap+1)
	}
	foundPinned, unpinned := false, 0
	for _, e := range hist {
		if e.Message == "pinned-summary" {
			foundPinned = e.Pinned
		} else if !e.Pinned {
			unpinned++
		}
	}
	if !foundPinned {
		t.Fatal("pinned summary was evicted by the log ring")
	}
	if unpinned != defaultLogBufferCap {
		t.Fatalf("unpinned retained = %d, want cap %d", unpinned, defaultLogBufferCap)
	}

	// RecentLogs(n) means n ordinary lines plus every pinned summary, in
	// chronological order.
	recent := a.RecentLogs(3)
	if len(recent) != 4 {
		t.Fatalf("RecentLogs(3) = %d entries, want 3 recent + 1 pinned", len(recent))
	}
	if recent[0].Message != "pinned-summary" || !recent[0].Pinned {
		t.Fatalf("RecentLogs(3)[0] = %+v, want the old pinned summary first", recent[0])
	}
	for i, e := range recent[1:] {
		if e.Message != "filler" || e.Pinned {
			t.Fatalf("RecentLogs(3)[%d] = %+v, want unpinned filler", i+1, e)
		}
	}
	if got := a.RecentLogs(1); len(got) != 2 || got[0].Message != "pinned-summary" {
		t.Fatalf("RecentLogs(1) = %+v, want pinned + newest filler", got)
	}
	if got := a.RecentLogs(0); len(got) != len(hist) {
		t.Fatalf("RecentLogs(0) = %d entries, want whole buffer %d", len(got), len(hist))
	}

	// Memory trim keeps the pinned summary while dropping older filler.
	a.trimMemoryNow(false)
	hist = a.LogHistory()
	foundPinned = false
	unpinned = 0
	for _, e := range hist {
		if e.Message == "pinned-summary" {
			foundPinned = e.Pinned
		} else if !e.Pinned {
			unpinned++
		}
	}
	if !foundPinned {
		t.Fatal("pinned summary was dropped by the memory trim")
	}
	if unpinned > trimmedLogBufferCap {
		t.Fatalf("unpinned after trim = %d, want <= %d", unpinned, trimmedLogBufferCap)
	}
}

func TestPinnedLogFrontendWiring(t *testing.T) {
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	if !strings.Contains(types, "pinned?: boolean") {
		t.Error("frontend LogEntry type is missing pinned?: boolean")
	}
	bindings := readLocalSrc(t, filepath.Join("frontend", "bindings", "nekogo", "models.ts"))
	if !strings.Contains(bindings, `"pinned"?: boolean`) {
		t.Error("Wails LogEntry model is missing the pinned field")
	}
	viewer := readFrontendSrc(t, filepath.Join("components", "LogViewer.vue"))
	if !strings.Contains(viewer, "!l.pinned && l.id <= connection.logsClearedThrough") {
		t.Error("LogViewer Clear watermark does not exempt pinned lines")
	}
	panel := readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue"))
	if !strings.Contains(panel, "l.pinned || l.id > connection.sniLogsClearedThrough") {
		t.Error("SNIPanel Clear watermark does not exempt pinned lines")
	}
	if !strings.Contains(panel, "capLogs(filteredLogs.value, 200)") ||
		!strings.Contains(panel, "capLogs([...logs.value, ...chunk], 1000)") {
		t.Error("SNIPanel log caps do not retain pinned lines")
	}
	store := readFrontendSrc(t, filepath.Join("stores", "aether.ts"))
	if !strings.Contains(store, "capLogs([...scanLogs.value, ...chunk], MAX_LOGS)") ||
		!strings.Contains(store, "scanLogs.value.filter((l) => l.pinned)") {
		t.Error("Aether log store does not retain pinned lines across caps/Clear")
	}
	if !strings.Contains(store, "retained") && !strings.Contains(store, "capLogs") {
		t.Error("Aether log store missing pinned-retention helper")
	}
}

func TestCountryFlagTemporarilyDisablesIran(t *testing.T) {
	flag := readFrontendSrc(t, filepath.Join("components", "CountryFlag.vue"))
	if !strings.Contains(flag, "if (code.value === 'IR') return ''") {
		t.Error("CountryFlag.vue does not suppress the Iran flag")
	}
	if !strings.Contains(flag, "Temporary: no suitable Iran flag image yet") {
		t.Error("CountryFlag.vue missing temporary-disable comment for Iran")
	}
}
