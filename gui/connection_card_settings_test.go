package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestConnectionCardExtrasDefaultOn: configs written before the two card
// toggles existed omit them, and both displays keep their historical on
// default. An explicit false must survive a save/read round-trip.
func TestConnectionCardExtrasDefaultOn(t *testing.T) {
	dir := t.TempDir()
	raw := `{"profiles":[],"settings":{"theme":"dark","mixedPort":2080}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := store.GetSettings()
	if s.ShowConnectionTimer == nil || !*s.ShowConnectionTimer {
		t.Fatalf("legacy config timer = %v, want effective true", s.ShowConnectionTimer)
	}
	if s.ShowLiveTraffic == nil || !*s.ShowLiveTraffic {
		t.Fatalf("legacy config live traffic = %v, want effective true", s.ShowLiveTraffic)
	}

	off := false
	s.ShowConnectionTimer = &off
	s.ShowLiveTraffic = &off
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	got := store.GetSettings()
	if got.ShowConnectionTimer == nil || *got.ShowConnectionTimer {
		t.Fatalf("saved timer off = %v, want explicit false", got.ShowConnectionTimer)
	}
	if got.ShowLiveTraffic == nil || *got.ShowLiveTraffic {
		t.Fatalf("saved live traffic off = %v, want explicit false", got.ShowLiveTraffic)
	}
}
