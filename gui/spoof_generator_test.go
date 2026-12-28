package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func newSpoofGeneratorTestApp(t *testing.T) (*App, *ConfigStore, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatalf("NewConfigStore: %v", err)
	}
	// Keep the background GeoIP goroutine out of temp-dir tests.
	s := store.GetSettings()
	s.GeoIPAutoDetect = false
	if err := store.SaveSettings(s); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	app := NewApp(store, make(chan LogEntry, 64))
	return app, store, dir
}

func newSpoofGeneratorSource() Profile {
	return Profile{
		Name:         "regular node",
		Core:         CoreSingBox,
		Protocol:     "vless",
		Address:      "104.16.1.1",
		Port:         443,
		IDOrPassword: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		Network:      "ws",
		TLS:          true,
		Path:         "/ws",
	}
}

func seedSpoofGeneratorSource(t *testing.T, store *ConfigStore, p Profile) Profile {
	t.Helper()
	saved, err := store.SaveProfile(p)
	if err != nil {
		t.Fatalf("seed source profile: %v", err)
	}
	return saved
}

func TestGenerateSpoofProfileNameSources(t *testing.T) {
	tests := []struct {
		name           string
		mutate         func(*Profile)
		wantServerName string
		wantHost       string
	}{
		{
			name: "host only source",
			mutate: func(p *Profile) {
				p.Host = "host-only.example.com"
			},
			wantServerName: "host-only.example.com",
			wantHost:       "host-only.example.com",
		},
		{
			name: "serverName only source",
			mutate: func(p *Profile) {
				p.ServerName = "sni-only.example.com"
			},
			wantServerName: "sni-only.example.com",
			wantHost:       "sni-only.example.com",
		},
		{
			name: "domain only source",
			mutate: func(p *Profile) {
				p.Address = "domain-only.example.com"
			},
			wantServerName: "domain-only.example.com",
			wantHost:       "domain-only.example.com",
		},
		{
			name: "loopback source with host",
			mutate: func(p *Profile) {
				p.Address = "127.0.0.1"
				p.Port = 1080
				p.Host = "loopback-host.example.com"
			},
			wantServerName: "loopback-host.example.com",
			wantHost:       "loopback-host.example.com",
		},
		{
			name: "loopback serverName falls back to host",
			mutate: func(p *Profile) {
				p.ServerName = "127.0.0.1"
				p.Host = "non-loopback.example.com"
			},
			wantServerName: "non-loopback.example.com",
			wantHost:       "non-loopback.example.com",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			app, store, _ := newSpoofGeneratorTestApp(t)
			src := newSpoofGeneratorSource()
			src.Name = "source " + tc.name
			tc.mutate(&src)
			src = seedSpoofGeneratorSource(t, store, src)
			before, ok := store.GetProfile(src.ID)
			if !ok {
				t.Fatal("source profile missing before generation")
			}
			// A pinned IP/SNI must never leak into the generated profile.
			if err := store.UpdateSNI(func(s *Settings) {
				s.SNISelectedIP = "198.51.100.23"
				s.SNISelectedSNI = "pinned.example.net"
			}); err != nil {
				t.Fatalf("UpdateSNI: %v", err)
			}

			saved, err := app.GenerateSpoofProfile(src.ID, "  Custom Name  ")
			if err != nil {
				t.Fatalf("GenerateSpoofProfile: %v", err)
			}
			if saved.ID == "" || saved.ID == src.ID {
				t.Fatalf("generated ID = %q, want a new non-empty id", saved.ID)
			}
			if saved.Name != "Custom Name" {
				t.Errorf("Name = %q, want trimmed custom name", saved.Name)
			}
			if saved.Core != CoreSpoof {
				t.Errorf("Core = %v, want CoreSpoof", saved.Core)
			}
			if saved.Address != "127.0.0.1" || saved.Port != 40443 {
				t.Errorf("generated endpoint = %s:%d, want 127.0.0.1:40443", saved.Address, saved.Port)
			}
			if saved.ServerName != tc.wantServerName {
				t.Errorf("ServerName = %q, want %q", saved.ServerName, tc.wantServerName)
			}
			if saved.Host != tc.wantHost {
				t.Errorf("Host = %q, want %q", saved.Host, tc.wantHost)
			}
			if strings.Contains(saved.Address, "198.51.100.23") || saved.ServerName == "pinned.example.net" || saved.Host == "pinned.example.net" {
				t.Errorf("pinned IP/SNI leaked into generated profile: %+v", saved)
			}

			after, ok := store.GetProfile(src.ID)
			if !ok {
				t.Fatal("source profile disappeared after generation")
			}
			if !reflect.DeepEqual(before, after) {
				t.Errorf("source profile changed:\nbefore: %+v\nafter:  %+v", before, after)
			}
			if after.Core != CoreSingBox {
				t.Errorf("source Core = %v, want unchanged CoreSingBox", after.Core)
			}
		})
	}
}

func TestGenerateSpoofProfileDefaultName(t *testing.T) {
	app, store, _ := newSpoofGeneratorTestApp(t)
	src := newSpoofGeneratorSource()
	src.Name = "My Node"
	src.Host = "example.com"
	src = seedSpoofGeneratorSource(t, store, src)

	for _, name := range []string{"", "   "} {
		saved, err := app.GenerateSpoofProfile(src.ID, name)
		if err != nil {
			t.Fatalf("GenerateSpoofProfile(%q): %v", name, err)
		}
		if saved.Name != "My Node (SNI Spoof)" {
			t.Errorf("Name(%q) = %q, want default", name, saved.Name)
		}
		// Remove it so the next loop iteration is not a duplicate.
		if err := store.DeleteProfile(saved.ID); err != nil {
			t.Fatalf("DeleteProfile: %v", err)
		}
	}
}

func TestGenerateSpoofProfileSanitizesDecoyStreamShaping(t *testing.T) {
	app, store, _ := newSpoofGeneratorTestApp(t)
	src := newSpoofGeneratorSource()
	src.Host = "decoy.example.com"
	src.Path = "/l33tLhx0SFASG4l9FERJ1g#TELEGRAM--MARAMBASHI--MARAMBASHI?ed=2560"
	src.DialMode = "Decoy222.auto.chatgpt.com"
	src.FinalMask = `{"tcp":[{"type":"fragment"}]}`
	src.TLSFragment = "1-3"
	src.TLSFragmentLen = "10-20"
	src.TLSFragmentInt = 2
	src = seedSpoofGeneratorSource(t, store, src)

	saved, err := app.GenerateSpoofProfile(src.ID, "")
	if err != nil {
		t.Fatalf("GenerateSpoofProfile: %v", err)
	}
	if saved.DialMode != "" || saved.FinalMask != "" || saved.TLSFragment != "" || saved.TLSFragmentLen != "" || saved.TLSFragmentInt != 0 {
		t.Errorf("stream shaping not stripped: %+v", saved)
	}
	if saved.Path != "/l33tLhx0SFASG4l9FERJ1g" {
		t.Errorf("Path = %q, want promo suffix stripped", saved.Path)
	}
	if saved.ServerName != "decoy.example.com" || saved.Host != "decoy.example.com" {
		t.Errorf("serverName/host = %q/%q, want decoy.example.com", saved.ServerName, saved.Host)
	}
}

func TestGenerateSpoofProfileClearsSubscriptionAndRuntimeFields(t *testing.T) {
	app, store, _ := newSpoofGeneratorTestApp(t)
	const subURL = "https://feed.example.net/subscription.txt"
	if _, err := store.AddSubscription(Subscription{URL: subURL, Name: "Feed"}); err != nil {
		t.Fatalf("AddSubscription: %v", err)
	}
	now := time.Now()
	src := newSpoofGeneratorSource()
	src.Name = "Feed node"
	src.Host = "feed.example.com"
	src.SubURL = subURL
	src.Group = "Feed"
	src.LastLatency = 123
	src.LastTestedAt = &now
	src.LastConnectedAt = now.Format(time.RFC3339)
	src.ConnectCount = 7
	src.CountryCode = "US"
	src.CountryName = "United States"
	src.CountryAt = &now
	src = seedSpoofGeneratorSource(t, store, src)

	saved, err := app.GenerateSpoofProfile(src.ID, "")
	if err != nil {
		t.Fatalf("GenerateSpoofProfile: %v", err)
	}
	if saved.SubURL != "" || saved.Group != "" {
		t.Errorf("subscription fields not cleared: subUrl=%q group=%q", saved.SubURL, saved.Group)
	}
	if saved.LastLatency != 0 || saved.LastTestedAt != nil || saved.LastConnectedAt != "" || saved.ConnectCount != 0 {
		t.Errorf("runtime fields not cleared: %+v", saved)
	}
	if saved.CountryCode != "" || saved.CountryName != "" || saved.CountryAt != nil {
		t.Errorf("country fields not cleared: %+v", saved)
	}

	// Deleting the source subscription with its profiles must leave the
	// generated standalone copy alone.
	n, err := app.DeleteSubscription(subURL, true)
	if err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}
	if n != 1 {
		t.Errorf("DeleteSubscription deleted %d profiles, want 1 (source only)", n)
	}
	if _, ok := store.GetProfile(src.ID); ok {
		t.Error("source profile still exists after subscription delete")
	}
	if _, ok := store.GetProfile(saved.ID); !ok {
		t.Error("generated profile was deleted with its source subscription")
	}
}

func TestGenerateSpoofProfileSurvivesReload(t *testing.T) {
	app, store, dir := newSpoofGeneratorTestApp(t)
	src := newSpoofGeneratorSource()
	src.Name = "Reload node"
	src.Host = "reload.example.com"
	src.Group = "Feed"
	src.SubURL = "https://feed.example.net/sub.txt"
	src = seedSpoofGeneratorSource(t, store, src)

	saved, err := app.GenerateSpoofProfile(src.ID, "")
	if err != nil {
		t.Fatalf("GenerateSpoofProfile: %v", err)
	}

	reloaded, err := NewConfigStore(dir)
	if err != nil {
		t.Fatalf("reload NewConfigStore: %v", err)
	}
	got, ok := reloaded.GetProfile(saved.ID)
	if !ok {
		t.Fatal("generated profile missing after reload")
	}
	if got.Core != CoreSpoof || got.Address != "127.0.0.1" || got.Port != 40443 {
		t.Errorf("reloaded profile = core %v %s:%d, want CoreSpoof 127.0.0.1:40443", got.Core, got.Address, got.Port)
	}
	if got.ServerName != "reload.example.com" || got.Host != "reload.example.com" {
		t.Errorf("reloaded serverName/host = %q/%q, want reload.example.com", got.ServerName, got.Host)
	}
	if got.SubURL != "" || got.Group != "" {
		t.Errorf("reloaded subscription fields = %q/%q, want empty", got.SubURL, got.Group)
	}
	if got.DialMode != "" || got.FinalMask != "" || got.TLSFragment != "" {
		t.Errorf("reloaded shaping = %q/%q/%q, want empty", got.DialMode, got.FinalMask, got.TLSFragment)
	}
}

func TestGenerateSpoofProfileRejectsInvalidSources(t *testing.T) {
	t.Run("missing source", func(t *testing.T) {
		app, _, _ := newSpoofGeneratorTestApp(t)
		_, err := app.GenerateSpoofProfile("does-not-exist", "")
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "not found") {
			t.Fatalf("error = %v, want not found", err)
		}
	})

	cases := []struct {
		name    string
		mutate  func(*Profile)
		wantSub string
	}{
		{
			name: "already CoreSpoof",
			mutate: func(p *Profile) {
				p.Core = CoreSpoof
			},
			wantSub: "already",
		},
		{
			name: "not eligible",
			mutate: func(p *Profile) {
				p.TLS = false
			},
			wantSub: "not eligible",
		},
		{
			name: "rawOutbound",
			mutate: func(p *Profile) {
				p.RawOutbound = `{"type":"vless","tag":"proxy"}`
			},
			wantSub: "rawOutbound",
		},
		{
			name: "IP address with no domain",
			mutate: func(p *Profile) {
				p.Address = "104.16.1.1"
			},
			wantSub: "no usable server name",
		},
		{
			name: "loopback serverName and host with IP address",
			mutate: func(p *Profile) {
				p.Address = "104.16.1.1"
				p.ServerName = "127.0.0.1"
				p.Host = "localhost"
			},
			wantSub: "no usable server name",
		},
		{
			name: "non-443 port",
			mutate: func(p *Profile) {
				p.Address = "example.com"
				p.Port = 8443
			},
			wantSub: "443",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, store, _ := newSpoofGeneratorTestApp(t)
			src := newSpoofGeneratorSource()
			tc.mutate(&src)
			src = seedSpoofGeneratorSource(t, store, src)
			beforeCount := len(store.ListProfiles())

			_, err := app.GenerateSpoofProfile(src.ID, "")
			if err == nil {
				t.Fatal("GenerateSpoofProfile succeeded, want error")
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantSub)) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if got := len(store.ListProfiles()); got != beforeCount {
				t.Errorf("profiles after rejected generate = %d, want %d", got, beforeCount)
			}
		})
	}
}

func TestGenerateSpoofProfileRejectsDuplicate(t *testing.T) {
	app, store, _ := newSpoofGeneratorTestApp(t)
	src := newSpoofGeneratorSource()
	src.Host = "dup.example.com"
	src = seedSpoofGeneratorSource(t, store, src)

	first, err := app.GenerateSpoofProfile(src.ID, "first")
	if err != nil {
		t.Fatalf("first GenerateSpoofProfile: %v", err)
	}
	if _, err := app.GenerateSpoofProfile(src.ID, "second"); err == nil {
		t.Fatal("second GenerateSpoofProfile succeeded, want duplicate error")
	} else if !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
		t.Fatalf("duplicate error = %q, want duplicate condition named", err.Error())
	}
	if got := len(store.ListProfiles()); got != 2 {
		t.Errorf("profile count = %d, want 2 (source + first generated)", got)
	}
	if _, ok := store.GetProfile(first.ID); !ok {
		t.Error("first generated profile missing")
	}
}

func TestGenerateSpoofProfileRendersRealDomainInSingBoxConfig(t *testing.T) {
	app, store, _ := newSpoofGeneratorTestApp(t)
	const domain = "real-domain.example.com"
	src := newSpoofGeneratorSource()
	src.Host = domain
	src = seedSpoofGeneratorSource(t, store, src)

	saved, err := app.GenerateSpoofProfile(src.ID, "")
	if err != nil {
		t.Fatalf("GenerateSpoofProfile: %v", err)
	}
	raw, err := BuildSingBoxConfig(&saved, DefaultSettings())
	if err != nil {
		t.Fatalf("BuildSingBoxConfig: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("decode sing-box config: %v", err)
	}
	outbounds, _ := cfg["outbounds"].([]any)
	var proxy map[string]any
	for _, o := range outbounds {
		if m, ok := o.(map[string]any); ok && m["tag"] == "proxy" {
			proxy = m
			break
		}
	}
	if proxy == nil {
		t.Fatal("no proxy outbound in rendered config")
	}
	tls, _ := proxy["tls"].(map[string]any)
	if tls == nil || tls["server_name"] != domain {
		t.Errorf("rendered tls.server_name = %v, want %q", tls["server_name"], domain)
	}
	transport, _ := proxy["transport"].(map[string]any)
	if transport == nil {
		t.Fatalf("rendered proxy has no transport: %v", proxy)
	}
	headers, _ := transport["headers"].(map[string]any)
	if headers == nil || headers["Host"] != domain {
		t.Errorf("rendered transport headers = %v, want Host %q", headers, domain)
	}
}
