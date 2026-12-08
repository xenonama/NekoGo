package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFreshInstallDefaultsDarkWithSidebarLabels: a machine that has never
// run NekoGo gets a dark interface and a labelled sidebar without asking.
func TestFreshInstallDefaultsDarkWithSidebarLabels(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := store.GetSettings()
	if s.Theme != "dark" {
		t.Fatalf("fresh theme = %q, want dark", s.Theme)
	}
	if s.SidebarLabels == nil || !*s.SidebarLabels {
		t.Fatalf("fresh sidebarLabels = %v, want effective true", s.SidebarLabels)
	}
}

// TestLegacyConfigDefaultsDarkWithSidebarLabels: configs written before
// these settings existed omit the keys. The zero values used to render a
// light, icons-only shell, so both are resolved to their on default on
// read; an explicit "light" / false is a user choice and must survive.
func TestLegacyConfigDefaultsDarkWithSidebarLabels(t *testing.T) {
	dir := t.TempDir()
	raw := `{"profiles":[],"settings":{"mixedPort":2080}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := store.GetSettings()
	if s.Theme != "dark" {
		t.Fatalf("legacy theme = %q, want dark", s.Theme)
	}
	if s.SidebarLabels == nil || !*s.SidebarLabels {
		t.Fatalf("legacy sidebarLabels = %v, want effective true", s.SidebarLabels)
	}

	// Explicit choices must not be overwritten by the defaults.
	light, off := "light", false
	s.Theme = light
	s.SidebarLabels = &off
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	got := store.GetSettings()
	if got.Theme != "light" {
		t.Fatalf("saved theme = %q, want light", got.Theme)
	}
	if got.SidebarLabels == nil || *got.SidebarLabels {
		t.Fatalf("saved sidebarLabels = %v, want explicit false", got.SidebarLabels)
	}
}
