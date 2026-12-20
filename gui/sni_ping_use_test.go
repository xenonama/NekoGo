package main

// Tests for the SNI tab's per-row "Ping & use" actions: an IP row is
// probed against the pinned decoy SNI and selected as primary when it
// passes; an SNI row is resolved over DoH, the answer is probed, and the
// address joins the IP pool and becomes primary together with the SNI.
// A failed probe must stamp the row and leave the current selection
// untouched.

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func pingTestApp(t *testing.T, ips []SNIIP, snis []SNISNI) (*App, *ConfigStore) {
	t.Helper()
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	if err := store.UpdateSNI(func(s *Settings) {
		s.SNIIPs = ips
		s.SNISNIs = snis
		s.SNISelectedIP = ""
		s.SNISelectedSNI = ""
	}); err != nil {
		t.Fatalf("seed SNI lists: %v", err)
	}
	return NewApp(store, make(chan LogEntry, 64)), store
}

func TestSpoofPingAndUseIPSelectsOnPass(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)

	no := false
	a, store := pingTestApp(t,
		[]SNIIP{
			{IP: "203.0.113.9", Source: "test"},
			{IP: "127.0.0.1", Source: "test", Selected: &no},
		},
		[]SNISNI{{Host: "example.com", Source: "test"}},
	)
	res, err := a.SpoofPingAndUseIP("127.0.0.1")
	if err != nil {
		t.Fatalf("SpoofPingAndUseIP: %v", err)
	}
	if !res.OK || res.IP != "127.0.0.1" || res.SNI != "example.com" {
		t.Fatalf("result = %+v, want OK 127.0.0.1/example.com", res)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" {
		t.Fatalf("primary IP = %q, want the pinged 127.0.0.1", got.SNISelectedIP)
	}
	for _, e := range got.SNIIPs {
		if e.IP == "127.0.0.1" {
			if !e.IsSelected() || !e.LastOK || e.LastAt == "" {
				t.Fatalf("pinged IP row = %+v, want selected + stamped", e)
			}
		}
	}
	if got.SNISNIs[0].LastOK != true || got.SNISNIs[0].LastAt == "" {
		t.Fatalf("SNI row = %+v, want the same probe stamp", got.SNISNIs[0])
	}
}

func TestSpoofPingAndUseSNIResolvesAddsAndSelects(t *testing.T) {
	forgetDoH(t, "example.com")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	f := newFakeDoH(t, map[string]string{"example.com": "127.0.0.1"})
	useDoH(t, f)
	// The fake answers loopback because the handshake target is the local
	// TLS server above; gate behaviour itself is covered elsewhere.
	allowLoopbackSpoofAnswers(t)

	a, store := pingTestApp(t,
		[]SNIIP{{IP: "203.0.113.9", Source: "test"}},
		[]SNISNI{{Host: "example.com", Source: "test"}},
	)
	res, err := a.SpoofPingAndUseSNI("Example.COM.")
	if err != nil {
		t.Fatalf("SpoofPingAndUseSNI: %v", err)
	}
	if !res.OK || res.IP != "127.0.0.1" || res.SNI != "example.com" {
		t.Fatalf("result = %+v, want OK 127.0.0.1/example.com", res)
	}
	if q := f.queries(); len(q) != 1 || q[0] != "example.com" {
		t.Fatalf("DoH queries = %v, want one for example.com", q)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("pins = %q/%q, want 127.0.0.1/example.com", got.SNISelectedIP, got.SNISelectedSNI)
	}
	if len(got.SNIIPs) != 2 {
		t.Fatalf("IP list = %+v, want the resolved address added", got.SNIIPs)
	}
	found := false
	for _, e := range got.SNIIPs {
		if e.IP == "127.0.0.1" {
			found = true
			if !e.IsSelected() || !e.LastOK || e.Source != "doh" {
				t.Fatalf("resolved IP row = %+v, want selected + stamped + source doh", e)
			}
		}
	}
	if !found {
		t.Fatal("resolved address did not join the IP pool")
	}
	if !got.SNISNIs[0].IsSelected() || !got.SNISNIs[0].LastOK {
		t.Fatalf("SNI row = %+v, want selected + stamped", got.SNISNIs[0])
	}
}

func TestSpoofPingAndUseIPFailureKeepsSelection(t *testing.T) {
	// A plain TCP listener accepts the connection and closes it, so the TLS
	// handshake fails immediately instead of waiting out a connect timeout.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	oldPort := sniScanPortOverride
	sniScanPortOverride = port
	t.Cleanup(func() { sniScanPortOverride = oldPort })

	a, store := pingTestApp(t,
		[]SNIIP{
			{IP: "203.0.113.9", Source: "test"},
			{IP: "127.0.0.1", Source: "test", Selected: boolPtr(false)},
		},
		[]SNISNI{{Host: "example.com", Source: "test"}},
	)
	res, err := a.SpoofPingAndUseIP("127.0.0.1")
	if err != nil {
		t.Fatalf("SpoofPingAndUseIP: %v", err)
	}
	if res.OK {
		t.Fatalf("result = %+v, want a failed handshake", res)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "" {
		t.Fatalf("primary IP = %q, want the failed probe to leave it empty", got.SNISelectedIP)
	}
	for _, e := range got.SNIIPs {
		if e.IP == "127.0.0.1" && (e.IsSelected() || e.LastOK || e.LastAt == "") {
			t.Fatalf("failed row = %+v, want unselected + failure stamp", e)
		}
	}
}

// With the opt-in auto scanner on, a failed IP-row ping makes the backend
// look for another checked SNI/IP pair and pin the working one.
func TestFailedPingAutoScanSelectsWorkingPair(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	a, store := pingTestApp(t,
		[]SNIIP{{IP: "127.0.0.1", Source: "test"}},
		[]SNISNI{
			{Host: "wrong.example.org", Source: "pinned-bad"},
			{Host: "example.com", Source: "good"},
		},
	)
	if err := store.UpdateSNI(func(s *Settings) {
		s.SNIAutoScanOnConnect = true
		s.SNISelectedIP = "127.0.0.1"
		s.SNISelectedSNI = "wrong.example.org"
	}); err != nil {
		t.Fatal(err)
	}
	res, err := a.SpoofPingAndUseIP("127.0.0.1")
	if err != nil {
		t.Fatalf("SpoofPingAndUseIP: %v", err)
	}
	if res.OK {
		t.Fatalf("result = %+v, want a failed handshake against the bad pinned SNI", res)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("pins after failed ping = %q / %q, want auto-selected 127.0.0.1 / example.com",
			got.SNISelectedIP, got.SNISelectedSNI)
	}
	good := false
	for _, e := range got.SNISNIs {
		switch e.Host {
		case "example.com":
			good = true
			if !e.LastOK || e.LastAt == "" || !e.IsSelected() {
				t.Fatalf("good SNI row = %+v, want checked + OK + stamped", e)
			}
		case "wrong.example.org":
			if e.LastOK || e.LastAt == "" {
				t.Fatalf("bad SNI row = %+v, want failed stamp", e)
			}
		}
	}
	if !good {
		t.Fatal("good SNI row missing after auto-scan")
	}
	if len(got.SNISNIs) != 2 || len(got.SNIIPs) != 1 {
		t.Fatalf("auto-scan changed list sizes: %d SNIs / %d IPs", len(got.SNISNIs), len(got.SNIIPs))
	}
	if !got.SNIIPs[0].LastOK || !got.SNIIPs[0].IsSelected() {
		t.Fatalf("IP row = %+v, want OK + selected after auto-scan", got.SNIIPs[0])
	}
}

func TestFailedPingAutoScanDisabledLeavesSelection(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	a, store := pingTestApp(t,
		[]SNIIP{{IP: "127.0.0.1", Source: "test"}},
		[]SNISNI{
			{Host: "wrong.example.org", Source: "pinned-bad"},
			{Host: "example.com", Source: "good"},
		},
	)
	if err := store.UpdateSNI(func(s *Settings) {
		s.SNIAutoScanOnConnect = false
		s.SNISelectedIP = "127.0.0.1"
		s.SNISelectedSNI = "wrong.example.org"
	}); err != nil {
		t.Fatal(err)
	}
	res, err := a.SpoofPingAndUseIP("127.0.0.1")
	if err != nil {
		t.Fatalf("SpoofPingAndUseIP: %v", err)
	}
	if res.OK {
		t.Fatalf("result = %+v, want failed handshake", res)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "wrong.example.org" {
		t.Fatalf("disabled auto-scan changed pins on failed ping: %q / %q", got.SNISelectedIP, got.SNISelectedSNI)
	}
	for _, e := range got.SNISNIs {
		if e.Host == "example.com" && e.LastAt != "" {
			t.Fatalf("disabled auto-scan probed the other SNI: %+v", e)
		}
	}
}

// A failed SNI-row ping (resolve OK, handshake fails) triggers the same
// fallback scan and pins a working checked pair.
func TestFailedSNIPingAutoScanSelectsWorkingPair(t *testing.T) {
	forgetDoH(t, "wrong.example.org")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	withLocalTLS(t, ts)
	f := newFakeDoH(t, map[string]string{"wrong.example.org": "127.0.0.1"})
	useDoH(t, f)
	allowLoopbackSpoofAnswers(t)
	a, store := pingTestApp(t,
		[]SNIIP{{IP: "127.0.0.1", Source: "test"}},
		[]SNISNI{
			{Host: "example.com", Source: "good"},
			{Host: "wrong.example.org", Source: "bad"},
		},
	)
	if err := store.UpdateSNI(func(s *Settings) {
		s.SNIAutoScanOnConnect = true
	}); err != nil {
		t.Fatal(err)
	}
	res, err := a.SpoofPingAndUseSNI("wrong.example.org")
	if err != nil {
		t.Fatalf("SpoofPingAndUseSNI: %v", err)
	}
	if res.OK {
		t.Fatalf("result = %+v, want failed handshake for the wrong decoy SNI", res)
	}
	got := store.GetSettings()
	if got.SNISelectedIP != "127.0.0.1" || got.SNISelectedSNI != "example.com" {
		t.Fatalf("pins after failed SNI ping = %q / %q, want auto-selected 127.0.0.1 / example.com",
			got.SNISelectedIP, got.SNISelectedSNI)
	}
	for _, e := range got.SNISNIs {
		switch e.Host {
		case "example.com":
			if !e.LastOK || e.LastAt == "" || !e.IsSelected() {
				t.Fatalf("good SNI row = %+v, want checked + OK + stamped", e)
			}
		case "wrong.example.org":
			if e.LastOK || e.LastAt == "" {
				t.Fatalf("bad SNI row = %+v, want failed stamp", e)
			}
		}
	}
	if len(got.SNISNIs) != 2 || len(got.SNIIPs) != 1 {
		t.Fatalf("auto-scan changed list sizes: %d SNIs / %d IPs", len(got.SNISNIs), len(got.SNIIPs))
	}
}
