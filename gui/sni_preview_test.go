package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpoofPreviewRendersWithoutSpawningOrWriting(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "sni-spoof.exe")
	if err := os.WriteFile(exe, []byte("mock"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldExe, oldDir := spoofExeOverride, spoofExeDirOverride
	spoofExeOverride = exe
	spoofExeDirOverride = dir
	t.Cleanup(func() { spoofExeOverride, spoofExeDirOverride = oldExe, oldDir })

	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateSNI(func(s *Settings) {
		s.SNISelectedIP = "104.21.0.1"
		s.SNISelectedSNI = "www.example.com"
		s.SNIConfig = SNIConfig{Method: "padding", Fingerprint: "Chrome", QUICMode: "block", IPMode: "ipv4", HandshakeTimeout: 2.5, MaxConnections: 77, FakeDelay: 0.25, SeqOverlap: 3, PaddingSize: 17}
	}); err != nil {
		t.Fatal(err)
	}
	p := Profile{
		ID: "preview-1", Name: "preview", Core: CoreSpoof,
		Protocol: "trojan", Address: "127.0.0.1", Port: 443,
		IDOrPassword: "super-secret", Network: "ws",
	}
	store.SaveProfile(p)
	app := NewApp(store, make(chan LogEntry, 64))

	pv, err := app.SpoofPreview(p.ID)
	if err != nil {
		t.Fatalf("SpoofPreview: %v", err)
	}
	if pv.EndpointIP != "104.21.0.1" || pv.EndpointPort != 443 || pv.FakeSNI != "www.example.com" {
		t.Fatalf("target = %s:%d sni=%s", pv.EndpointIP, pv.EndpointPort, pv.FakeSNI)
	}
	wantCfgPath := filepath.Join(dir, fmt.Sprintf("spoof-config-%d.json", pv.ListenPort))
	wantArgv := []string{exe, "run", "-c", wantCfgPath}
	if strings.Join(pv.Argv, "|") != strings.Join(wantArgv, "|") {
		t.Fatalf("argv = %v, want %v", pv.Argv, wantArgv)
	}
	if pv.ListenPort < 1 || pv.ListenHost != "127.0.0.1" {
		t.Fatalf("listen = %s:%d", pv.ListenHost, pv.ListenPort)
	}
	if _, err := os.Stat(pv.ConfigPath); !os.IsNotExist(err) {
		t.Fatalf("preview wrote config file: %v", err)
	}
	if app.spoofMgr.IsRunning() {
		t.Fatal("preview started the spoof engine")
	}
	if strings.Contains(pv.ConfigJSON, "super-secret") {
		t.Fatal("preview config leaked profile credentials")
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(pv.ConfigJSON), &cfg); err != nil {
		t.Fatalf("configJson invalid: %v", err)
	}
	if cfg["LISTEN_HOST"] != "127.0.0.1" || cfg["MODE"] != "SNI Only" || int(cfg["LISTEN_PORT"].(float64)) != pv.ListenPort {
		t.Fatalf("config header mismatch: %v", cfg)
	}
	if cfg["BYPASS_METHOD"] != "padding" || cfg["TLS_FINGERPRINT"] != "chrome" || cfg["MAX_CONNECTIONS"].(float64) != 77 {
		t.Fatalf("SNIConfig knobs missing: %v", cfg)
	}
	if pv.Route == "" || len(pv.Warnings) == 0 {
		t.Fatalf("route/warnings missing: %+v", pv)
	}
}

func TestSpoofPreviewRejectsIneligible(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 16))
	if _, err := app.SpoofPreview("missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing profile error = %v", err)
	}
	bad := Profile{ID: "bad", Name: "bad", Core: CoreSingBox, Protocol: "trojan", Address: "127.0.0.1"}
	store.SaveProfile(bad)
	if _, err := app.SpoofPreview("bad"); err == nil || !strings.Contains(err.Error(), "not a CoreSpoof profile") {
		t.Fatalf("wrong-core error = %v", err)
	}
	vmess := Profile{ID: "vmess", Name: "vmess", Core: CoreSpoof, Protocol: "vmess", Address: "127.0.0.1"}
	store.SaveProfile(vmess)
	if _, err := app.SpoofPreview("vmess"); err == nil || !strings.Contains(err.Error(), "trojan or vless") {
		t.Fatalf("wrong-protocol error = %v", err)
	}
}
