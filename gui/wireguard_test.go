package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Valid base64 32-byte keys used across the WireGuard tests.
var (
	testWgPrivateKey    = base64.StdEncoding.EncodeToString(bytesRepeat(0x11, 32))
	testWgPeerPublicKey = base64.StdEncoding.EncodeToString(bytesRepeat(0x22, 32))
)

func bytesRepeat(v byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = v
	}
	return b
}

func testWireGuardProfile(core CoreType) Profile {
	return Profile{
		Name: "wg-test", Core: core, Protocol: "wireguard",
		Address: "162.159.192.1", Port: 2408,
		WireGuardPrivateKey:    testWgPrivateKey,
		WireGuardPeerPublicKey: testWgPeerPublicKey,
	}
}

func TestWireGuardValidation(t *testing.T) {
	p := testWireGuardProfile(CoreSingBox)
	if err := validateWireGuardProfile(&p); err != nil {
		t.Fatalf("valid profile rejected: %v", err)
	}
	if p.WireGuardAddress != wgDefaultLocalAddress || p.WireGuardMTU != wgDefaultMTU || p.WireGuardKeepalive != wgDefaultKeepalive {
		t.Fatalf("defaults not applied: %+v", p)
	}

	cases := []struct {
		name string
		edit func(*Profile)
	}{
		{"missing private key", func(p *Profile) { p.WireGuardPrivateKey = "" }},
		{"short private key", func(p *Profile) { p.WireGuardPrivateKey = base64.StdEncoding.EncodeToString([]byte("short")) }},
		{"missing peer key", func(p *Profile) { p.WireGuardPeerPublicKey = "" }},
		{"bad address", func(p *Profile) { p.WireGuardAddress = "not-an-ip" }},
		{"bad prefix", func(p *Profile) { p.WireGuardAddress = "172.16.0.2/99" }},
		{"bad mtu", func(p *Profile) { p.WireGuardMTU = 100 }},
		{"bad keepalive", func(p *Profile) { p.WireGuardKeepalive = -1 }},
		{"bad reserved", func(p *Profile) { p.WireGuardReserved = "1,2" }},
		{"reserved out of range", func(p *Profile) { p.WireGuardReserved = "0,0,999" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := testWireGuardProfile(CoreSingBox)
			p.WireGuardAddress = wgDefaultLocalAddress
			p.WireGuardMTU = wgDefaultMTU
			p.WireGuardKeepalive = wgDefaultKeepalive
			tc.edit(&p)
			if err := validateWireGuardProfile(&p); err == nil {
				t.Fatalf("invalid profile accepted: %+v", p)
			}
		})
	}

	// A bare IP gets a /32, a reserved "0,0,0" parses to three bytes.
	p = testWireGuardProfile(CoreSingBox)
	p.WireGuardAddress = "172.16.0.9"
	p.WireGuardReserved = "0,0,0"
	if err := validateWireGuardProfile(&p); err != nil {
		t.Fatalf("bare IP + reserved rejected: %v", err)
	}
	addrs, _ := parseWireGuardAddresses("172.16.0.9")
	if len(addrs) != 1 || addrs[0] != "172.16.0.9/32" {
		t.Fatalf("bare address normalized to %v", addrs)
	}
	reserved, _ := parseWireGuardReserved("0,0,0")
	if len(reserved) != 3 {
		t.Fatalf("reserved = %v", reserved)
	}
}

func TestBuildSingBoxWireGuardOutbound(t *testing.T) {
	s := DefaultSettings()
	p := testWireGuardProfile(CoreSingBox)
	p.WireGuardReserved = "1,2,3"
	cfg, err := BuildSingBoxConfig(&p, s)
	if err != nil {
		t.Fatalf("BuildSingBoxConfig: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(cfg), &doc); err != nil {
		t.Fatalf("config not JSON: %v", err)
	}
	// Current sing-box removed the legacy wireguard outbound fields
	// (local_address/peer_public_key); the profile must be a top-level
	// endpoint, with no wireguard outbound left behind.
	if outbounds, _ := doc["outbounds"].([]any); len(outbounds) > 0 {
		for _, raw := range outbounds {
			ob, _ := raw.(map[string]any)
			if ob["type"] == "wireguard" {
				t.Fatalf("legacy wireguard outbound still present:\n%s", cfg)
			}
		}
	}
	endpoints, _ := doc["endpoints"].([]any)
	var wg map[string]any
	for _, raw := range endpoints {
		ep, _ := raw.(map[string]any)
		if ep["type"] == "wireguard" {
			wg = ep
		}
	}
	if wg == nil {
		t.Fatalf("no wireguard endpoint in:\n%s", cfg)
	}
	if wg["tag"] != "proxy" {
		t.Errorf("endpoint tag = %v, want proxy", wg["tag"])
	}
	if wg["private_key"] != testWgPrivateKey {
		t.Errorf("private_key = %v", wg["private_key"])
	}
	if wg["mtu"] != float64(wgDefaultMTU) {
		t.Errorf("mtu = %v", wg["mtu"])
	}
	addrs, _ := wg["address"].([]any)
	if len(addrs) != 1 || addrs[0] != wgDefaultLocalAddress {
		t.Errorf("address = %v", wg["address"])
	}
	peers, _ := wg["peers"].([]any)
	if len(peers) != 1 {
		t.Fatalf("peers = %v", wg["peers"])
	}
	peer, _ := peers[0].(map[string]any)
	if peer["address"] != p.Address || peer["port"] != float64(p.Port) {
		t.Errorf("peer endpoint wrong: %v:%v", peer["address"], peer["port"])
	}
	if peer["public_key"] != testWgPeerPublicKey {
		t.Errorf("peer public_key = %v", peer["public_key"])
	}
	if peer["persistent_keepalive_interval"] != float64(wgDefaultKeepalive) {
		t.Errorf("keepalive = %v", peer["persistent_keepalive_interval"])
	}
	allowed, _ := peer["allowed_ips"].([]any)
	if len(allowed) != 2 || allowed[0] != "0.0.0.0/0" || allowed[1] != "::/0" {
		t.Errorf("allowed_ips = %v", peer["allowed_ips"])
	}
	res, _ := peer["reserved"].([]any)
	if len(res) != 3 || res[0] != float64(1) || res[2] != float64(3) {
		t.Errorf("reserved = %v", peer["reserved"])
	}
	route, _ := doc["route"].(map[string]any)
	if route["final"] != "proxy" {
		t.Errorf("route.final = %v, want proxy (the endpoint tag)", route["final"])
	}
}

// TestBuildSingBoxWireGuardPassesCoreCheck verifies the rendered endpoint
// config against the shipped cores when their binaries exist. This is the
// regression guard for generated WireGuard profiles failing at Connect.
func TestBuildSingBoxWireGuardPassesCoreCheck(t *testing.T) {
	s := DefaultSettings()
	p := testWireGuardProfile(CoreSingBox)
	p.WireGuardReserved = "1,2,3"
	raw, err := BuildSingBoxConfig(&p, s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wireguard.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, core := range []string{
		filepath.Join("build", "bin", "nekogo_core.exe"),
		filepath.Join("build", "bin", "sing-box.exe"),
	} {
		if _, err := os.Stat(core); err != nil {
			continue
		}
		checked++
		if out, err := exec.Command(core, "check", "-c", path).CombinedOutput(); err != nil {
			t.Errorf("%s rejected WireGuard config: %v\n%s\nconfig:\n%s", core, err, out, raw)
		}
	}
	if checked == 0 {
		t.Skip("no sing-box core binaries in build/bin")
	}
}

func TestBuildXrayWireGuardOutbound(t *testing.T) {
	s := DefaultSettings()
	p := testWireGuardProfile(CoreXray)
	p.WireGuardKeepalive = 30
	cfg, err := BuildXrayConfig(&p, s, "127.0.0.1:10085")
	if err != nil {
		t.Fatalf("BuildXrayConfig: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(cfg), &doc); err != nil {
		t.Fatalf("config not JSON: %v", err)
	}
	outbounds, _ := doc["outbounds"].([]any)
	var wg map[string]any
	for _, raw := range outbounds {
		ob, _ := raw.(map[string]any)
		if ob["protocol"] == "wireguard" {
			wg = ob
		}
	}
	if wg == nil {
		t.Fatalf("no wireguard outbound in:\n%s", cfg)
	}
	settings, _ := wg["settings"].(map[string]any)
	if settings["secretKey"] != testWgPrivateKey {
		t.Errorf("secretKey = %v", settings["secretKey"])
	}
	peers, _ := settings["peers"].([]any)
	if len(peers) != 1 {
		t.Fatalf("peers = %v", settings["peers"])
	}
	peer, _ := peers[0].(map[string]any)
	if peer["publicKey"] != testWgPeerPublicKey {
		t.Errorf("peer publicKey = %v", peer["publicKey"])
	}
	if peer["endpoint"] != "162.159.192.1:2408" {
		t.Errorf("peer endpoint = %v", peer["endpoint"])
	}
	if peer["keepAlive"] != float64(30) {
		t.Errorf("peer keepAlive = %v", peer["keepAlive"])
	}
}

func TestBuildMihomoWireGuardProxy(t *testing.T) {
	s := DefaultSettings()
	p := testWireGuardProfile(CoreMihomo)
	p.WireGuardReserved = "0,0,0"
	p.WireGuardAddress = "172.16.0.2/32, 2606:4700:110::2/128"
	cfg, err := BuildMihomoConfig(&p, s, 19090, "x")
	if err != nil {
		t.Fatalf("BuildMihomoConfig: %v", err)
	}
	if !strings.Contains(cfg, "type: wireguard") && !strings.Contains(cfg, `"type":"wireguard"`) && !strings.Contains(cfg, "type: \"wireguard\"") {
		// Fall back to decoded map check below; formatting varies.
	}
	got := firstMihomoProxy(t, cfg)
	if got["type"] != "wireguard" {
		t.Fatalf("type = %v, want wireguard", got["type"])
	}
	if got["server"] != p.Address || got["port"] != float64(p.Port) {
		t.Errorf("endpoint wrong: %v:%v", got["server"], got["port"])
	}
	if got["private-key"] != testWgPrivateKey || got["public-key"] != testWgPeerPublicKey {
		t.Errorf("keys wrong: %v / %v", got["private-key"], got["public-key"])
	}
	if got["ip"] != "172.16.0.2/32" {
		t.Errorf("ip = %v, want only the IPv4 prefix", got["ip"])
	}
	if got["ipv6"] != "2606:4700:110::2/128" {
		t.Errorf("ipv6 = %v, want the IPv6 prefix in mihomo's ipv6 field", got["ipv6"])
	}
	if got["mtu"] != float64(wgDefaultMTU) || got["persistent-keepalive"] != float64(wgDefaultKeepalive) {
		t.Errorf("mtu/keepalive = %v/%v", got["mtu"], got["persistent-keepalive"])
	}
	if got["udp"] != true {
		t.Errorf("udp = %v", got["udp"])
	}
}

func TestWireGuardIPv6Endpoint(t *testing.T) {
	if got := wireGuardEndpoint("2001:db8::1", 2408); got != "[2001:db8::1]:2408" {
		t.Fatalf("wireGuardEndpoint(ipv6) = %q", got)
	}
	if got := wireGuardEndpoint("162.159.192.1", 2408); got != "162.159.192.1:2408" {
		t.Fatalf("wireGuardEndpoint(ipv4) = %q", got)
	}
	p := testWireGuardProfile(CoreSingBox)
	if err := validateWireGuardProfile(&p); err != nil {
		t.Fatal(err)
	}
}

func TestWireGuardRawOutboundKeepsPrecedence(t *testing.T) {
	s := DefaultSettings()
	// Missing native keys: a raw WireGuard profile must still build from
	// RawOutbound exactly as before and never be rejected by the typed
	// WireGuard validation.
	p := Profile{
		Name: "raw-wg", Core: CoreSingBox, Protocol: "wireguard",
		Address: "162.159.192.1", Port: 2408,
		RawOutbound: `{"type":"wireguard","tag":"custom-wg","server":"198.51.100.7","server_port":51820,"local_address":["10.0.0.2/32"],"private_key":"` + testWgPrivateKey + `","peer_public_key":"` + testWgPeerPublicKey + `"}`,
	}
	if err := validateProfileForSave(p); err != nil {
		t.Fatalf("raw WireGuard profile rejected: %v", err)
	}
	cfg, err := BuildSingBoxConfig(&p, s)
	if err != nil {
		t.Fatalf("BuildSingBoxConfig(raw wg): %v", err)
	}
	// Raw outbounds are always re-tagged "proxy" (route.final and the SNI /
	// chain rewrites look the tag up by name); the raw body must win over
	// the typed fields on the profile.
	if !strings.Contains(cfg, `"server":"198.51.100.7"`) || !strings.Contains(cfg, `"server_port":51820`) {
		t.Fatalf("raw WireGuard outbound not used:\n%s", cfg)
	}
	if strings.Contains(cfg, "162.159.192.1") || strings.Contains(cfg, `"server_port":2408`) {
		t.Fatalf("native WireGuard mapping overrode rawOutbound:\n%s", cfg)
	}
	if !strings.Contains(cfg, `"tag":"proxy"`) {
		t.Fatalf("raw WireGuard outbound was not re-tagged proxy:\n%s", cfg)
	}
}

func TestPreviewProfileConfigAllEngines(t *testing.T) {
	a := newGeoTestApp(t)
	p := testWireGuardProfile(CoreSingBox)
	for _, engine := range []string{"", "custom", "upstream", "xray", "mihomo"} {
		cfg, err := a.PreviewProfileConfig(p, engine)
		if err != nil {
			t.Fatalf("PreviewProfileConfig(%q): %v", engine, err)
		}
		if !strings.Contains(cfg, "wireguard") {
			t.Errorf("PreviewProfileConfig(%q) has no wireguard marker:\n%s", engine, cfg)
		}
		switch engine {
		case "xray":
			if !strings.Contains(cfg, `"protocol"`) {
				t.Errorf("xray preview missing protocol:\n%s", cfg)
			}
		case "mihomo":
			if !strings.Contains(cfg, "type: wireguard") && !strings.Contains(cfg, `"type":`) {
				t.Errorf("mihomo preview missing wireguard proxy:\n%s", cfg)
			}
		}
	}
	if _, err := a.PreviewProfileConfig(testWireGuardProfile(CoreSingBox), "bogus"); err == nil {
		t.Fatal("unknown engine accepted")
	}
}
