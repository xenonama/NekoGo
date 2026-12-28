package main

// Tests for PattN/Patterniha dialMode + Decoy222 support, promo-path
// normalization, and the Decoy222 -> SNI-spoofing conversion safeguards.

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateDialModeTable(t *testing.T) {
	valid := []string{
		"",
		"oob.0",
		"oob.0,0",
		"oob._",
		"ttl.10",
		"ttl.1,2,255",
		"ttl4._;oob6.0",
		"oob.0;ttl.10",
		"oob4.0;oob6.0",
		"Decoy222.chatgpt.com",
		"Decoy222.auto.chatgpt.com",
		"Decoy222.ipopt.chatgpt.com",
		"Decoy222.1.chatgpt",
		"Decoy222.255.example.com",
		"Decoy222.hello.chatgpt.com",
		"Decoy222.swap.chatgpt.com",
		"Decoy222.clienthello.chatgpt.com",
		"Decoy222.hello.hello",
		"Decoy222.strict.chatgpt.com",
		"Decoy222.strict.transmitfile.hello.1.chatgpt.com",
		"Decoy222.transmitfile.foo.com",
		"Decoy222.embed.10.chatgpt.com",
		"Decoy222.embed.auto.chatgpt.com",
		"Decoy222.hex.001122334455",
		"Decoy222.hex.0x001122334455",
		"Decoy222.get.foo.bar.com",
		"Decoy222.post.foo.com",
	}
	for _, dm := range valid {
		p := &Profile{DialMode: dm}
		if err := validateDialMode(p); err != nil {
			t.Errorf("validateDialMode(%q) = %v, want nil", dm, err)
		}
	}
	invalid := []string{
		"OOB.0",
		"oob",
		"oob.",
		"oob.256",
		"ttl.0",
		"ttl.256",
		"oob 0",
		"oob.0 ",
		"oob.0;;ttl.10",
		"oob.0;oob.0",
		"oob.0;oob4.0",
		"ttl.10;ttl6.10",
		"oob.0;ttl.10;Decoy222.auto.chatgpt.com",
		"Decoy222.auto.chatgpt.com;Decoy222.auto.chatgpt.com",
		"Decoy222.0.chatgpt.com",
		"Decoy222.255.1.1.1.1", // remaining name is an IP literal
		"Decoy222.256.chatgpt.com",
		"Decoy222.010.chatgpt.com",
		"Decoy222.hello",
		"Decoy222.auto-ipopt.foo.com",
		"Decoy222.embed.md5.chatgpt.com",
		"Decoy222.embed.ipopt.chatgpt.com",
		"Decoy222.hex.0011223344",
		"Decoy222.hex.zzzzzzzzzzzz",
		"Decoy222.hostname.foo.com",
		"Decoy222.hellostart.foo.com",
		"Decoy222.transmitfile",
		"Decoy222.",
		"Decoy222..chatgpt.com",
		"Decoy222.chatgpt.com.",
	}
	for _, dm := range invalid {
		p := &Profile{DialMode: dm}
		if err := validateDialMode(p); err == nil {
			t.Errorf("validateDialMode(%q) = nil, want error", dm)
		}
	}
}

func TestNormalizeTransportPath(t *testing.T) {
	tests := []struct {
		network, in, want string
	}{
		{"ws", "/l33tLhx0SFASG4l9FERJ1g#TELEGRAM--MARAMBASHI--MARAMBASHI?ed=2560", "/l33tLhx0SFASG4l9FERJ1g"},
		{"ws", "/ws#TELEGRAM--PLANB_NET--?ed=2560", "/ws"},
		{"ws", "/tyxyws?ed#Telegram---PLANB_NET--", "/tyxyws?ed"},
		{"ws", "  /ws  ", "/ws"},
		{"ws", "#only-promo", "/"},
		{"xhttp", "/x#promo", "/x"},
		{"httpupgrade", "/up#promo", "/up"},
		{"ws", "", ""},
		{"tcp", "/raw#keep", "/raw#keep"},
		{"grpc", "svc#keep", "svc#keep"},
	}
	for _, tc := range tests {
		if got := normalizeTransportPath(tc.network, tc.in); got != tc.want {
			t.Errorf("normalizeTransportPath(%q, %q) = %q, want %q", tc.network, tc.in, got, tc.want)
		}
	}
}

func TestDialModeRealDecoyLinkShapes(t *testing.T) {
	tests := []struct {
		name     string
		link     string
		wantPath string
		wantDM   string
	}{
		{
			name:     "encoded promo hash ws ed",
			link:     "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@104.16.124.96:443?type=ws&security=tls&sni=abibas.nl.eu.org&host=abibas.nl.eu.org&path=%2Fl33tLhx0SFASG4l9FERJ1g%23TELEGRAM--MARAMBASHI--MARAMBASHI%3Fed%3D2560&fp=chrome&dialMode=Decoy222.auto.chatgpt.com#Decoy222",
			wantPath: "/l33tLhx0SFASG4l9FERJ1g",
			wantDM:   "Decoy222.auto.chatgpt.com",
		},
		{
			name:     "encoded promo hash dyws ed",
			link:     "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@104.16.124.96:443?type=ws&security=tls&sni=abibas.nl.eu.org&host=abibas.nl.eu.org&path=%2Ftyxyws%3Fed%23Telegram---PLANB_NET%3Fed%3D2560&dialMode=Decoy222.auto.chatgpt.com#PLANB",
			wantPath: "/tyxyws?ed",
			wantDM:   "Decoy222.auto.chatgpt.com",
		},
		{
			name:     "raw hash inside query value",
			link:     "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@104.16.124.96:443?type=ws&security=tls&sni=abibas.nl.eu.org&host=abibas.nl.eu.org&path=/ws#TELEGRAM--PLANB_NET--?ed=2560&dialMode=Decoy222.auto.chatgpt.com&fp=chrome#PLANB",
			wantPath: "/ws",
			wantDM:   "Decoy222.auto.chatgpt.com",
		},
		{
			name:     "xhttp promo path",
			link:     "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@188.114.99.0:443?type=xhttp&security=tls&sni=usa.fortunate.de5.net&host=usa.fortunate.de5.net&path=%2Fxhttp%23Telegram---PLANB%3Fed%3D2560&mode=packet-up&dialMode=Decoy222.auto.chatgpt.com#X",
			wantPath: "/xhttp",
			wantDM:   "Decoy222.auto.chatgpt.com",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := parseOneLink(tc.link)
			if err != nil {
				t.Fatalf("parseOneLink: %v", err)
			}
			if p.Path != tc.wantPath {
				t.Errorf("Path = %q, want %q", p.Path, tc.wantPath)
			}
			if p.DialMode != tc.wantDM {
				t.Errorf("DialMode = %q, want %q", p.DialMode, tc.wantDM)
			}
			if p.Core != CoreXray {
				t.Errorf("Core = %v, want xray for a dialMode link", p.Core)
			}
			// The Xray stream must carry the option verbatim and the
			// request target must no longer include the promo fragment.
			out, err := mapProfileToXrayOutbound(p)
			if err != nil {
				t.Fatalf("mapProfileToXrayOutbound: %v", err)
			}
			stream, _ := out["streamSettings"].(map[string]any)
			sockopt, _ := stream["sockopt"].(map[string]any)
			if got := sockopt["dialMode"]; got != tc.wantDM {
				t.Errorf("streamSettings.sockopt.dialMode = %v, want %q", got, tc.wantDM)
			}
			ws, _ := stream["wsSettings"].(map[string]any)
			if tc.wantPath != "" && p.Network == "ws" {
				if got := ws["path"]; got != tc.wantPath {
					t.Errorf("wsSettings.path = %v, want %q", got, tc.wantPath)
				}
			}
			xh, _ := stream["xhttpSettings"].(map[string]any)
			if p.Network == "xhttp" {
				if got := xh["path"]; got != tc.wantPath {
					t.Errorf("xhttpSettings.path = %v, want %q", got, tc.wantPath)
				}
			}
		})
	}
}

func TestDialModeRealOOBAndDecoyImportCore(t *testing.T) {
	fm := `{"tcp": [{"type": "merge", "settings": {"times": 100, "delayMs": 30, "maxBytes": 16384}}, {"type": "fragment", "settings": {"packets": "1-1", "lengths": ["43"], "delays": ["30"], "maxSplit": "2"}}]}`
	decoyLink := "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@188.114.99.0:443" +
		"?type=ws&security=tls&sni=usa.fortunate.de5.net&host=usa.fortunate.de5.net" +
		"&path=%2Fws%3Fed%23Telegram---PLANB&fp=chrome&alpn=h2" +
		"&dialMode=Decoy222.auto.chatgpt.com#Decoy222"
	oobLink := "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@[2606:4700:4408::ac40:9bd1]:443" +
		"?type=ws&security=tls&sni=usa.fortunate.de5.net&host=usa.fortunate.de5.net" +
		"&path=%2Fws%3Fed%23Telegram---PLANB&fp=chrome&alpn=h2" +
		"&dialMode=oob.0,0&fm=" + url.QueryEscape(fm) + "#IPv6%20oob"

	// Preview must already classify both real-shape links as Xray.
	preview, bad := previewText(decoyLink+"\n"+oobLink, "")
	if len(preview) != 2 || bad != 0 {
		t.Fatalf("preview = %d profiles / %d invalid, want 2/0", len(preview), bad)
	}
	for i := range preview {
		if preview[i].Core != CoreXray {
			t.Errorf("preview[%d] Core = %v, want xray", i, preview[i].Core)
		}
	}

	decoy, err := parseOneLink(decoyLink)
	if err != nil {
		t.Fatalf("parse decoy: %v", err)
	}
	if decoy.Core != CoreXray || decoy.DialMode != "Decoy222.auto.chatgpt.com" {
		t.Fatalf("decoy = core %v dialMode %q, want xray/Decoy222.auto.chatgpt.com", decoy.Core, decoy.DialMode)
	}
	if decoy.FinalMask != "" {
		t.Errorf("decoy FinalMask = %q, want empty (Decoy222 must keep ClientHello intact)", decoy.FinalMask)
	}
	if decoy.Path != "/ws?ed" {
		t.Errorf("decoy Path = %q, want /ws?ed", decoy.Path)
	}

	oob, err := parseOneLink(oobLink)
	if err != nil {
		t.Fatalf("parse oob: %v", err)
	}
	if oob.Core != CoreXray || oob.DialMode != "oob.0,0" {
		t.Fatalf("oob = core %v dialMode %q, want xray/oob.0,0", oob.Core, oob.DialMode)
	}
	if oob.FinalMask == "" || !strings.Contains(oob.FinalMask, `"type":"merge"`) || !strings.Contains(oob.FinalMask, `"type":"fragment"`) {
		t.Errorf("oob FinalMask = %q, want merge+fragment mask", oob.FinalMask)
	}
	if oob.TLSFragment != "1-1" || oob.TLSFragmentLen != "43-43" || oob.TLSFragmentInt != 30 {
		t.Errorf("oob fragment = %q/%q/%d, want 1-1/43-43/30", oob.TLSFragment, oob.TLSFragmentLen, oob.TLSFragmentInt)
	}
	if oob.Address != "2606:4700:4408::ac40:9bd1" || oob.Port != 443 {
		t.Errorf("oob endpoint = %s:%d", oob.Address, oob.Port)
	}
	out, err := mapProfileToXrayOutbound(oob)
	if err != nil {
		t.Fatalf("mapProfileToXrayOutbound(oob): %v", err)
	}
	stream, _ := out["streamSettings"].(map[string]any)
	sockopt, _ := stream["sockopt"].(map[string]any)
	if sockopt["dialMode"] != "oob.0,0" {
		t.Errorf("oob xray sockopt.dialMode = %v, want oob.0,0", sockopt["dialMode"])
	}
	mask, _ := stream["finalmask"].(map[string]any)
	if mask == nil || mask["tcp"] == nil {
		t.Errorf("oob xray finalmask missing: %v", stream["finalmask"])
	}

	for _, p := range []*Profile{decoy, oob} {
		for _, engine := range []string{"custom", "upstream", "xray", "mihomo"} {
			choice, err := resolveProfileCore(p, Settings{CoreEngine: engine})
			if err != nil {
				t.Fatalf("resolveProfileCore(%s, %s): %v", p.Name, engine, err)
			}
			if choice.Profile.Core != CoreXray || choice.Engine != "xray" {
				t.Errorf("%s with engine %q resolved to core=%v engine=%q, want xray", p.Name, engine, choice.Profile.Core, choice.Engine)
			}
		}
	}

	// End-to-end import stores both on Xray with their shaping intact.
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 32))
	res, err := app.ImportLinks(decoyLink + "\n" + oobLink)
	if err != nil {
		t.Fatalf("ImportLinks: %v", err)
	}
	if len(res.Profiles) != 2 || res.Invalid != 0 {
		t.Fatalf("import = %d profiles / %d invalid, want 2/0", len(res.Profiles), res.Invalid)
	}
	for _, p := range res.Profiles {
		if p.Core != CoreXray {
			t.Errorf("imported %q Core = %v, want xray", p.Name, p.Core)
		}
		stored, ok := store.GetProfile(p.ID)
		if !ok {
			t.Fatalf("stored profile %q missing", p.Name)
		}
		if stored.Core != CoreXray || stored.DialMode == "" {
			t.Errorf("stored %q = core %v dialMode %q", stored.Name, stored.Core, stored.DialMode)
		}
	}
}

func TestUpdateSubscriptionsUpgradesLegacyShapingInPlace(t *testing.T) {
	fm := `{"tcp": [{"type": "merge", "settings": {"times": 100, "delayMs": 30, "maxBytes": 16384}}, {"type": "fragment", "settings": {"packets": "1-1", "lengths": ["43"], "delays": ["30"], "maxSplit": "2"}}]}`
	decoyLink := "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@188.114.99.0:443" +
		"?type=ws&security=tls&sni=usa.fortunate.de5.net&host=usa.fortunate.de5.net" +
		"&path=%2Fws%3Fed%23Telegram---PLANB&fp=chrome&alpn=h2" +
		"&dialMode=Decoy222.auto.chatgpt.com#Decoy222%20old"
	oobLink := "vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@[2606:4700:4408::ac40:9bd1]:443" +
		"?type=ws&security=tls&sni=usa.fortunate.de5.net&host=usa.fortunate.de5.net" +
		"&path=%2Fws%3Fed%23Telegram---PLANB&fp=chrome&alpn=h2" +
		"&dialMode=oob.0,0&fm=" + url.QueryEscape(fm) + "#IPv6%20oob%20old"
	srv := subFeedServer(t, func() string { return decoyLink + "\n" + oobLink })

	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddSubscription(Subscription{URL: srv.URL, Name: "Patterniha"}); err != nil {
		t.Fatal(err)
	}
	// Seed the two rows exactly as an earlier build stored them: core
	// sing-box, no dialMode/finalMask/fragment, promo fragment left in
	// the ws path, but the same connection identity as the feed links.
	decoy, err := parseOneLink(decoyLink)
	if err != nil {
		t.Fatal(err)
	}
	oob, err := parseOneLink(oobLink)
	if err != nil {
		t.Fatal(err)
	}
	oldDecoy := *decoy
	oldDecoy.ID, oldDecoy.Core = "olddecoy1", CoreSingBox
	oldDecoy.Group, oldDecoy.SubURL = "Patterniha", srv.URL
	oldDecoy.DialMode, oldDecoy.FinalMask = "", ""
	oldDecoy.Path = "/ws?ed#Telegram---PLANB"
	oldOob := *oob
	oldOob.ID, oldOob.Core = "oldoob001", CoreSingBox
	oldOob.Group, oldOob.SubURL = "Patterniha", srv.URL
	oldOob.DialMode, oldOob.FinalMask = "", ""
	oldOob.TLSFragment, oldOob.TLSFragmentLen, oldOob.TLSFragmentInt = "", "", 0
	oldOob.Path = "/ws?ed#Telegram---PLANB"
	if _, err := store.SaveProfiles([]Profile{oldDecoy, oldOob}); err != nil {
		t.Fatal(err)
	}

	app := NewApp(store, make(chan LogEntry, 32))
	res, err := app.UpdateSubscriptions()
	if err != nil {
		t.Fatalf("UpdateSubscriptions: %v", err)
	}
	if len(res.Profiles) != 0 || res.Invalid != 0 {
		t.Fatalf("refresh result = %d new / %d invalid, want 0/0 (in-place upgrades)", len(res.Profiles), res.Invalid)
	}
	if got := len(store.ListProfiles()); got != 2 {
		t.Fatalf("profiles after refresh = %d, want 2 (no duplicates)", got)
	}

	gotDecoy, ok := store.GetProfile("olddecoy1")
	if !ok {
		t.Fatal("upgraded decoy lost its id")
	}
	if gotDecoy.Core != CoreXray || gotDecoy.DialMode != "Decoy222.auto.chatgpt.com" {
		t.Errorf("decoy after refresh = core %v dialMode %q, want xray/Decoy222.auto.chatgpt.com", gotDecoy.Core, gotDecoy.DialMode)
	}
	if gotDecoy.Path != "/ws?ed" {
		t.Errorf("decoy Path = %q, want /ws?ed", gotDecoy.Path)
	}
	if gotDecoy.Name != "Decoy222 old" || gotDecoy.Group != "Patterniha" || gotDecoy.SubURL != srv.URL {
		t.Errorf("decoy identity changed: %q/%q/%q", gotDecoy.Name, gotDecoy.Group, gotDecoy.SubURL)
	}

	gotOob, ok := store.GetProfile("oldoob001")
	if !ok {
		t.Fatal("upgraded oob lost its id")
	}
	if gotOob.Core != CoreXray || gotOob.DialMode != "oob.0,0" {
		t.Errorf("oob after refresh = core %v dialMode %q, want xray/oob.0,0", gotOob.Core, gotOob.DialMode)
	}
	if gotOob.FinalMask == "" || gotOob.TLSFragment != "1-1" {
		t.Errorf("oob shaping missing after refresh: finalMask=%q fragment=%q", gotOob.FinalMask, gotOob.TLSFragment)
	}
	if gotOob.Path != "/ws?ed" {
		t.Errorf("oob Path = %q, want /ws?ed", gotOob.Path)
	}
	if gotOob.Name != "IPv6 oob old" || gotOob.Group != "Patterniha" || gotOob.SubURL != srv.URL {
		t.Errorf("oob identity changed: %q/%q/%q", gotOob.Name, gotOob.Group, gotOob.SubURL)
	}

	// A second refresh is a no-op: the upgraded rows dedupe cleanly.
	res2, err := app.UpdateSubscriptions()
	if err != nil {
		t.Fatalf("second UpdateSubscriptions: %v", err)
	}
	if len(res2.Profiles) != 0 || len(store.ListProfiles()) != 2 {
		t.Fatalf("second refresh = %d new / %d total, want 0/2", len(res2.Profiles), len(store.ListProfiles()))
	}
}

func TestMigrateStreamShapingCore(t *testing.T) {
	profiles := []Profile{
		{Protocol: "vless", Core: CoreSingBox, DialMode: "Decoy222.auto.chatgpt.com"},
		{Protocol: "vless", Core: CoreSingBox, FinalMask: `{"tcp":[]}`},
		{Protocol: "vless", Core: CoreSingBox},
		{Protocol: "aether", Core: CoreSingBox, DialMode: "oob.0"},
		{Protocol: "vless", Core: CoreSpoof, DialMode: "oob.0"},
		{Protocol: "vless", Core: CoreSingBox, RawOutbound: `{}`, DialMode: "oob.0"},
		{Protocol: "vless", Core: CoreXray, FinalMask: `{"tcp":[]}`},
	}
	if n := migrateStreamShapingCore(profiles); n != 2 {
		t.Fatalf("migrateStreamShapingCore = %d, want 2", n)
	}
	want := []CoreType{CoreXray, CoreXray, CoreSingBox, CoreSingBox, CoreSpoof, CoreSingBox, CoreXray}
	for i, w := range want {
		if profiles[i].Core != w {
			t.Errorf("profile[%d] core = %v, want %v", i, profiles[i].Core, w)
		}
	}

	// Loading an existing config applies the same core correction in place.
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.SaveProfile(Profile{
		Name: "old dialMode", Protocol: "vless", Core: CoreSingBox,
		Address: "1.2.3.4", Port: 443, IDOrPassword: "u",
		Network: "tcp", DialMode: "oob.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.GetProfile(saved.ID)
	if !ok || got.Core != CoreXray {
		t.Fatalf("reloaded profile = %+v (ok=%v), want core xray", got, ok)
	}
}

func TestLegacyDecoyNameNotAutoTaggedSpoof(t *testing.T) {
	profiles := []Profile{
		{Name: "Decoy222 domain", Protocol: "vless", Core: CoreSingBox, Address: "edge.example.com", Port: 443, IDOrPassword: "u", Network: "ws", TLS: true},
		{Name: "IPv6 oob domain", Protocol: "vless", Core: CoreSingBox, Address: "edge.example.com", Port: 443, IDOrPassword: "u", Network: "ws", TLS: true},
		{Name: "Plain domain", Protocol: "vless", Core: CoreSingBox, Address: "edge.example.com", Port: 443, IDOrPassword: "u", Network: "ws", TLS: true},
	}
	if n := migrateSpoofProfiles(profiles); n != 1 {
		t.Fatalf("migrateSpoofProfiles = %d, want 1", n)
	}
	if profiles[0].Core != CoreSingBox || profiles[1].Core != CoreSingBox || profiles[2].Core != CoreSpoof {
		t.Fatalf("cores = %v/%v/%v, want sing-box/sing-box/spoof", profiles[0].Core, profiles[1].Core, profiles[2].Core)
	}
	if n := migrateStreamShapingCore(profiles); n != 2 {
		t.Fatalf("migrateStreamShapingCore = %d, want 2", n)
	}
	if profiles[0].Core != CoreXray || profiles[0].DialMode != "Decoy222.auto.chatgpt.com" {
		t.Errorf("Decoy222 domain = core %v dialMode %q", profiles[0].Core, profiles[0].DialMode)
	}
	if profiles[1].Core != CoreXray || profiles[1].DialMode != "oob.0,0" {
		t.Errorf("IPv6 oob domain = core %v dialMode %q", profiles[1].Core, profiles[1].DialMode)
	}
}

func TestMigrateLegacyDecoyProfilesByName(t *testing.T) {
	profiles := []Profile{
		{Name: "Decoy222 CF_122213391 | a159f2", Protocol: "vless", Core: CoreSingBox},
		{Name: "IPv6 oob CF_122213391 | a159f2", Protocol: "vless", Core: CoreSingBox},
		{Name: "Decoy222 to spoof", Protocol: "vless", Core: CoreSpoof},
		{Name: "Decoy222 raw", Protocol: "vless", Core: CoreSingBox, RawOutbound: `{}`},
		{Name: "Decoy222 aether", Protocol: "aether", Core: CoreSingBox},
		{Name: "IPv6 oob xhttp", Protocol: "vless", Core: CoreMihomo},
		{Name: "Decoy2221 unrelated", Protocol: "vless", Core: CoreSingBox},
		{Name: "Plain node", Protocol: "vless", Core: CoreSingBox},
		{Name: "IPv6 oob with mask", Protocol: "vless", Core: CoreSingBox, FinalMask: `{"tcp":[]}`},
		{Name: "F&F CF", Protocol: "vless", Core: CoreSingBox, FinalMask: `{"tcp":[]}`},
	}
	if n := migrateStreamShapingCore(profiles); n != 4 {
		t.Fatalf("migrateStreamShapingCore = %d, want 4", n)
	}
	wantCores := []CoreType{CoreXray, CoreXray, CoreSpoof, CoreSingBox, CoreSingBox, CoreMihomo, CoreSingBox, CoreSingBox, CoreXray, CoreXray}
	for i, w := range wantCores {
		if profiles[i].Core != w {
			t.Errorf("profile[%d] %q core = %v, want %v", i, profiles[i].Name, profiles[i].Core, w)
		}
	}
	if profiles[0].DialMode != "Decoy222.auto.chatgpt.com" {
		t.Errorf("legacy Decoy222 dialMode = %q", profiles[0].DialMode)
	}
	if profiles[1].DialMode != "oob.0,0" {
		t.Errorf("legacy IPv6 oob dialMode = %q", profiles[1].DialMode)
	}
	if profiles[8].DialMode != "oob.0,0" {
		t.Errorf("legacy IPv6 oob with existing mask dialMode = %q", profiles[8].DialMode)
	}
	for i := 2; i <= 4; i++ {
		if profiles[i].DialMode != "" {
			t.Errorf("profile[%d] %q should not be seeded: dialMode=%q", i, profiles[i].Name, profiles[i].DialMode)
		}
	}

	// Loading an existing config upgrades stale feed rows in place.
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	decoy, err := store.SaveProfile(Profile{
		Name: "Decoy222 old", Protocol: "vless", Core: CoreSingBox,
		Address: "188.114.99.0", Port: 443, IDOrPassword: "u", Network: "ws",
	})
	if err != nil {
		t.Fatal(err)
	}
	spoof, err := store.SaveProfile(Profile{
		Name: "Decoy222 to spoof", Protocol: "vless", Core: CoreSpoof,
		Address: "104.18.42.163", Port: 443, IDOrPassword: "u", Network: "ws",
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	gotDecoy, ok := reloaded.GetProfile(decoy.ID)
	if !ok || gotDecoy.Core != CoreXray || gotDecoy.DialMode != "Decoy222.auto.chatgpt.com" {
		t.Fatalf("reloaded stale decoy = %+v (ok=%v), want xray/Decoy222.auto.chatgpt.com", gotDecoy, ok)
	}
	gotSpoof, ok := reloaded.GetProfile(spoof.ID)
	if !ok || gotSpoof.Core != CoreSpoof || gotSpoof.DialMode != "" {
		t.Fatalf("reloaded spoof profile = %+v (ok=%v), want untouched spoof", gotSpoof, ok)
	}
}

func TestDialModeForcesXrayAndRendersSockopt(t *testing.T) {
	p := &Profile{
		Protocol: "vless", Address: "104.16.124.96", Port: 443,
		IDOrPassword: "u", Network: "ws", TLS: true,
		ServerName: "abibas.nl.eu.org", Path: "/ws#TELEGRAM--x?ed=2560",
		DialMode: "Decoy222.auto.chatgpt.com",
	}
	for _, engine := range []string{"custom", "upstream", "xray", "mihomo"} {
		choice, err := resolveProfileCore(p, Settings{CoreEngine: engine})
		if err != nil {
			t.Fatalf("resolveProfileCore(%q): %v", engine, err)
		}
		if choice.Profile.Core != CoreXray || choice.Engine != "xray" {
			t.Fatalf("engine %q resolved dialMode profile to core=%d engine=%q, want xray", engine, choice.Profile.Core, choice.Engine)
		}
	}
	raw, err := BuildXrayConfig(p, Settings{MixedPort: 2080}, "127.0.0.1:10085")
	if err != nil {
		t.Fatalf("BuildXrayConfig: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("decode xray config: %v", err)
	}
	obs, _ := cfg["outbounds"].([]any)
	var proxy map[string]any
	for _, o := range obs {
		if m, ok := o.(map[string]any); ok && m["tag"] == "proxy" {
			proxy = m
		}
	}
	if proxy == nil {
		t.Fatal("no proxy outbound")
	}
	stream, _ := proxy["streamSettings"].(map[string]any)
	sockopt, _ := stream["sockopt"].(map[string]any)
	if got := sockopt["dialMode"]; got != p.DialMode {
		t.Errorf("rendered sockopt.dialMode = %v, want %q", got, p.DialMode)
	}
	ws, _ := stream["wsSettings"].(map[string]any)
	if got := ws["path"]; got != "/ws" {
		t.Errorf("rendered ws path = %v, want /ws", got)
	}
}

// TestXrayOutboundSettingsFlat: Xray 26.12+ (patterniha/Xray-core fork,
// needed for dialMode/Decoy222) removed the legacy vnext/servers nested
// outbound settings. Every outbound our renderer emits must use the flat
// shape accepted by both the fork and the older 26.9.x engine.
func TestXrayOutboundSettingsFlat(t *testing.T) {
	profiles := []Profile{
		{Protocol: "vless", Address: "a.example", Port: 443, IDOrPassword: "u", Flow: "xtls-rprx-vision", TLS: true, ServerName: "a.example"},
		{Protocol: "vmess", Address: "a.example", Port: 443, IDOrPassword: "u", Security: "auto"},
		{Protocol: "trojan", Address: "a.example", Port: 443, IDOrPassword: "pw", TLS: true, ServerName: "a.example"},
		{Protocol: "shadowsocks", Address: "a.example", Port: 8388, Method: "aes-256-gcm", IDOrPassword: "pw"},
		{Protocol: "aether", AetherEnginePort: 40999},
	}
	for _, p := range profiles {
		out, err := mapProfileToXrayOutbound(&p)
		if err != nil {
			t.Fatalf("%s: %v", p.Protocol, err)
		}
		st, _ := out["settings"].(map[string]any)
		if _, bad := st["vnext"]; bad {
			t.Errorf("%s outbound still has legacy vnext: %v", p.Protocol, st)
		}
		if _, bad := st["servers"]; bad {
			t.Errorf("%s outbound still has legacy servers: %v", p.Protocol, st)
		}
		if st["address"] == nil || st["port"] == nil {
			t.Errorf("%s outbound lacks flat address/port: %v", p.Protocol, st)
		}
	}
}

func TestDialModeShareLinkRoundTrip(t *testing.T) {
	// VLESS: promo path is normalized and dialMode is emitted.
	p := Profile{
		Name: "decoy", Address: "104.16.124.96", Port: 443,
		Protocol: "vless", IDOrPassword: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		Network: "ws", TLS: true, ServerName: "abibas.nl.eu.org", Host: "abibas.nl.eu.org",
		Path:     "/l33tLhx0SFASG4l9FERJ1g#TELEGRAM--MARAMBASHI?ed=2560",
		DialMode: "Decoy222.auto.chatgpt.com",
	}
	app, saved := shareTestApp(t, p)
	got := roundTrip(t, app, saved.ID)
	if got.DialMode != p.DialMode {
		t.Errorf("vless round-trip DialMode = %q, want %q", got.DialMode, p.DialMode)
	}
	if got.Path != "/l33tLhx0SFASG4l9FERJ1g" {
		t.Errorf("vless round-trip Path = %q", got.Path)
	}
	link, _ := app.BuildShareLink(saved.ID)
	if strings.Contains(link, "%23") || !strings.Contains(link, "dialMode=Decoy222.auto.chatgpt.com") {
		t.Errorf("vless share link = %q", link)
	}

	// VMess JSON carries dialMode too.
	vm := Profile{
		Name: "vm", Address: "104.16.124.96", Port: 443,
		Protocol: "vmess", IDOrPassword: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		Network: "ws", TLS: true, ServerName: "abibas.nl.eu.org", Host: "abibas.nl.eu.org",
		Path:     "/ws#TELEGRAM--PLANB?ed=2560",
		DialMode: "ttl.10",
	}
	app2, saved2 := shareTestApp(t, vm)
	vmLink, err := app2.BuildShareLink(saved2.ID)
	if err != nil {
		t.Fatalf("vmess BuildShareLink: %v", err)
	}
	vmGot := roundTrip(t, app2, saved2.ID)
	if vmGot.DialMode != "ttl.10" || vmGot.Path != "/ws" {
		t.Errorf("vmess round-trip DialMode=%q Path=%q", vmGot.DialMode, vmGot.Path)
	}
	if !strings.Contains(vmLink, "vmess://") {
		t.Errorf("vmess link = %q", vmLink)
	}
}

func TestDialModeWireGuardRoundTrip(t *testing.T) {
	p := testWireGuardProfile(CoreXray)
	p.DialMode = "Decoy222.auto.chatgpt.com"
	link, err := buildWireGuardLink(&p)
	if err != nil {
		t.Fatalf("buildWireGuardLink: %v", err)
	}
	if !strings.Contains(link, "dialMode=Decoy222.auto.chatgpt.com") {
		t.Fatalf("wireguard link lacks dialMode: %q", link)
	}
	got, err := parseWireGuardLink(link)
	if err != nil {
		t.Fatalf("parseWireGuardLink: %v", err)
	}
	if got.DialMode != p.DialMode {
		t.Errorf("wireguard DialMode = %q, want %q", got.DialMode, p.DialMode)
	}
	parsed, err := parseOneLink(link)
	if err != nil {
		t.Fatalf("parseOneLink(wireguard): %v", err)
	}
	if parsed.Core != CoreXray || parsed.DialMode != p.DialMode {
		t.Errorf("wireguard import = core %v dialMode %q, want xray/%q", parsed.Core, parsed.DialMode, p.DialMode)
	}
	// The Xray WireGuard outbound keeps the dialMode sockopt too.
	out, err := mapProfileToXrayOutbound(&p)
	if err != nil {
		t.Fatalf("mapProfileToXrayOutbound: %v", err)
	}
	stream, _ := out["streamSettings"].(map[string]any)
	sockopt, _ := stream["sockopt"].(map[string]any)
	if sockopt["dialMode"] != p.DialMode {
		t.Errorf("wireguard rendered sockopt = %v", sockopt)
	}
}

func TestDialModeAetherLinkRoundTrip(t *testing.T) {
	// Aether keeps dialMode on the profile for link round-tripping even
	// though its main SOCKS outbound does not render it.
	p := &Profile{
		Protocol: "aether", Core: CoreSingBox, Name: "ae",
		Aether:   aetherSettings{Protocol: "masque"},
		DialMode: "Decoy222.auto.chatgpt.com",
	}
	built, err := buildAetherLink(p)
	if err != nil {
		t.Fatalf("buildAetherLink: %v", err)
	}
	if !strings.Contains(built, "dialMode=Decoy222.auto.chatgpt.com") {
		t.Fatalf("aether link lacks dialMode: %q", built)
	}
	got, err := parseAetherLink(built)
	if err != nil {
		t.Fatalf("parseAetherLink: %v", err)
	}
	if got.DialMode != p.DialMode {
		t.Errorf("aether DialMode = %q, want %q", got.DialMode, p.DialMode)
	}
}

func TestSaveSpoofProfileSanitizesDecoyFields(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 8))
	saved, err := app.SaveProfile(Profile{
		Name: "Decoy222 to spoof", Core: CoreSpoof, Protocol: "vless",
		Address: "104.16.124.96", Port: 443, IDOrPassword: "u",
		Network: "ws", TLS: true, ServerName: "abibas.nl.eu.org", Host: "abibas.nl.eu.org",
		Path:           "/l33tLhx0SFASG4l9FERJ1g#TELEGRAM--MARAMBASHI--MARAMBASHI?ed=2560",
		DialMode:       "Decoy222.auto.chatgpt.com",
		FinalMask:      `{"tcp":[]}`,
		TLSFragment:    "tlshello",
		TLSFragmentLen: "10-20",
		TLSFragmentInt: 1,
	})
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	if saved.DialMode != "" || saved.FinalMask != "" || saved.TLSFragment != "" || saved.TLSFragmentLen != "" || saved.TLSFragmentInt != 0 {
		t.Errorf("spoof profile kept decoy stream shaping: %+v", saved)
	}
	if saved.Path != "/l33tLhx0SFASG4l9FERJ1g" {
		t.Errorf("spoof Path = %q, want normalized", saved.Path)
	}
	// The saved copy reloads clean.
	reloaded, ok := app.store.GetProfile(saved.ID)
	if !ok {
		t.Fatal("saved profile missing")
	}
	if reloaded.DialMode != "" || reloaded.Path != "/l33tLhx0SFASG4l9FERJ1g" {
		t.Errorf("reloaded = %+v", reloaded)
	}
}

func TestDialModeEditorUIAndFarsi(t *testing.T) {
	form := readFrontendSrc(t, filepath.Join("components", "ProfileForm.vue"))
	for _, want := range []string{
		"Dial mode",
		`<option value="oob.0" />`,
		`<option value="oob.0,0" />`,
		`<option value="ttl.10" />`,
		`<option value="Decoy222.auto.chatgpt.com" />`,
		"PattN by Patterniha",
		"patterniha/PattN",
		"patterniha/Xray-core",
		"dialMode: ''",
	} {
		if !strings.Contains(form, want) {
			t.Errorf("ProfileForm.vue dialMode editor is missing %q", want)
		}
	}
	if strings.Contains(form, "\uFFFD") {
		t.Error("ProfileForm.vue contains U+FFFD replacement characters")
	}
	fa := readFrontendSrc(t, filepath.Join("locales", "fa.ts"))
	for _, want := range []string{
		`"Dial mode":`,
		`PattN by Patterniha (patterniha/PattN); Decoy222 requires patterniha/Xray-core.`,
		`"dialMode must be a string":`,
		`"dialMode cannot contain whitespace":`,
		`"Decoy222 needs the ClientHello intact; disable TLS fragmentation/finalmask for this profile":`,
	} {
		if !strings.Contains(fa, want) {
			t.Errorf("fa.ts is missing dialMode translation key %q", want)
		}
	}
	if strings.Contains(fa, "\uFFFD") {
		t.Error("fa.ts contains U+FFFD replacement characters")
	}
	editor := readFrontendSrc(t, filepath.Join("components", "JsonEditorModal.vue"))
	for _, want := range []string{"dialMode must be a string", "dialMode cannot contain whitespace"} {
		if !strings.Contains(editor, want) {
			t.Errorf("JsonEditorModal.vue is missing dialMode validation %q", want)
		}
	}
}

func TestSanitizeSpoofProfileKeepsTransportFields(t *testing.T) {
	in := Profile{
		Protocol: "vless", Network: "xhttp", Path: "/x#promo",
		DialMode: "oob.0", FinalMask: "{}", TLSFragment: "1-3",
		TLSFragmentLen: "10-20", TLSFragmentInt: 2,
	}
	got := sanitizeSpoofProfile(in)
	if got.DialMode != "" || got.FinalMask != "" || got.TLSFragment != "" || got.TLSFragmentLen != "" || got.TLSFragmentInt != 0 {
		t.Errorf("stream shaping not cleared: %+v", got)
	}
	if got.Path != "/x" {
		t.Errorf("Path = %q, want /x", got.Path)
	}
	if got.Protocol != "vless" || got.Network != "xhttp" {
		t.Errorf("transport fields changed: %+v", got)
	}
}
