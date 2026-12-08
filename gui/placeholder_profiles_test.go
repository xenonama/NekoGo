package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRemovePlaceholderProfiles: the old SNI-NekoBox config shipped demo
// rows at example.com:443 with no credentials. They cannot connect and
// should not survive a migration into NekoGo. A real profile at the same
// address (it has credentials) and any other profile must be kept.
func TestRemovePlaceholderProfiles(t *testing.T) {
	profiles := []Profile{
		{ID: "srv-jp", Protocol: "vless", Address: "example.com", Port: 443},
		{ID: "srv-sg", Protocol: "vless", Address: "EXAMPLE.COM.", Port: 443},
		{ID: "real", Protocol: "vless", Address: "example.com", Port: 443, IDOrPassword: "uuid"},
		{ID: "raw", Protocol: "vless", Address: "example.com", Port: 443, RawOutbound: `{"type":"vless"}`},
		{ID: "other", Protocol: "vless", Address: "example.org", Port: 443},
		{ID: "port", Protocol: "vless", Address: "example.com", Port: 8443},
	}
	removed := removePlaceholderProfiles(&profiles)
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 (the credential-less example.com:443 rows)", removed)
	}
	if len(profiles) != 4 {
		t.Fatalf("kept %d profiles, want 4: %+v", len(profiles), profiles)
	}
	for _, p := range profiles {
		if p.ID == "srv-jp" {
			t.Fatal("placeholder survived")
		}
	}
}

// TestConfigLoadRemovesPlaceholderProfiles: a config.json that still holds
// the legacy demo rows is cleaned on load and the cleanup is written back,
// so a reset/reinstall does not bring them back from the migrated file.
func TestConfigLoadRemovesPlaceholderProfiles(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "profiles": [
    {"id": "srv-jp", "name": "Japan", "core": 0, "protocol": "vless", "address": "example.com", "port": 443},
    {"id": "srv-sg", "name": "Singapore", "core": 0, "protocol": "vless", "address": "example.com", "port": 443},
    {"id": "real", "name": "Real", "core": 0, "protocol": "vless", "address": "example.com", "port": 443, "idOrPassword": "uuid"}
  ],
  "settings": {"mixedPort": 2080}
}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := store.ListProfiles()
	if len(got) != 1 || got[0].ID != "real" {
		t.Fatalf("profiles after load = %+v, want only the real one", got)
	}
	// The cleanup must reach disk, not just memory.
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || string(raw) == legacy {
		t.Fatal("cleanup was not persisted")
	}
}
