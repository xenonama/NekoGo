package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestRepairRemovesDuplicatesOrphansAndDanglingRefs(t *testing.T) {
	dir := t.TempDir()
	store, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	node := Profile{
		ID:           "first",
		Name:         "Tokyo",
		Protocol:     "vless",
		Address:      "example.org",
		Port:         443,
		IDOrPassword: "uuid",
		TLS:          true,
		Network:      "ws",
		Group:        "Asia",
	}
	twin := node
	twin.ID = "keep"
	twin.Name = "Tokyo copy"
	if _, err := store.SaveProfiles([]Profile{node, twin}); err != nil {
		t.Fatal(err)
	}

	s := store.GetSettings()
	s.ActiveProfileID = "deleted"
	s.ProxyGroups = []string{"Asia", "Asia", "", "Europe"}
	s.CollapsedProxyGroups = []string{"Asia", "Ghost"}
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	// SaveSettings preserves the existing feed set, so add these through
	// the same API the import path uses.
	for _, sub := range []Subscription{
		{URL: "https://example.com/sub", Name: "good"},
		{URL: "not a url", Name: "broken"},
		{URL: "ftp://example.com/sub", Name: "wrong scheme"},
	} {
		if _, err := store.AddSubscription(sub); err != nil {
			t.Fatal(err)
		}
	}

	// A sidecar row for a profile that no longer exists is exactly what
	// the old implementation left behind.
	stale := configState{
		Version:  configStateVersion,
		Profiles: map[string]profileRuntimeState{"deleted": {LastLatency: 22}},
	}
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.statePath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := store.Repair("keep")
	if err != nil {
		t.Fatal(err)
	}
	if !report.Changed {
		t.Fatal("repair reported no change")
	}
	if report.PrunedStateEntries != 1 {
		t.Errorf("PrunedStateEntries = %d, want 1", report.PrunedStateEntries)
	}
	if report.ClearedActiveProfile != "deleted" {
		t.Errorf("ClearedActiveProfile = %q", report.ClearedActiveProfile)
	}
	if len(report.RemovedProfiles) != 1 {
		t.Errorf("RemovedProfiles = %v, want the twin", report.RemovedProfiles)
	}
	if len(report.RemovedSubscriptions) != 2 {
		t.Errorf("RemovedSubscriptions = %v, want the malformed pair", report.RemovedSubscriptions)
	}
	if report.RemovedCollapsed != 1 {
		t.Errorf("RemovedCollapsed = %d, want the ghost group", report.RemovedCollapsed)
	}

	profiles := store.ListProfiles()
	if len(profiles) != 1 {
		t.Fatalf("profiles = %+v, want the protected duplicate only", profiles)
	}
	if profiles[0].ID != "keep" {
		t.Fatalf("kept profile = %q, want the connected/protected id", profiles[0].ID)
	}
	settings := store.GetSettings()
	if settings.ActiveProfileID != "" {
		t.Errorf("ActiveProfileID = %q, want cleared", settings.ActiveProfileID)
	}
	if got := len(settings.Subscriptions); got != 1 {
		t.Errorf("subscriptions = %d, want 1", got)
	}
	if got := len(settings.ProxyGroups); got != 2 {
		t.Errorf("proxy groups = %v, want the de-duplicated pair", settings.ProxyGroups)
	}
	if got := settings.CollapsedProxyGroups; len(got) != 1 || got[0] != "Asia" {
		t.Errorf("collapsed groups = %v, want [Asia]", got)
	}

	// The sidecar must not retain the deleted profile id.
	state, exists, err := readConfigState(store.statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("state.json disappeared")
	}
	if _, ok := state.Profiles["deleted"]; ok {
		t.Fatal("stale state row survived the repair")
	}

	// And the cleanup is durable: a fresh load sees the same shape.
	reopened, err := NewConfigStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(reopened.ListProfiles()); got != 1 {
		t.Errorf("reopened profiles = %d, want 1", got)
	}
	if got := reopened.GetSettings().ActiveProfileID; got != "" {
		t.Errorf("reopened ActiveProfileID = %q, want cleared", got)
	}
}

func TestRepairLeavesCleanConfigAlone(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveProfiles([]Profile{{
		ID:           "one",
		Name:         "One",
		Protocol:     "vless",
		Address:      "example.org",
		Port:         443,
		IDOrPassword: "uuid",
	}}); err != nil {
		t.Fatal(err)
	}
	report, err := store.Repair("one")
	if err != nil {
		t.Fatal(err)
	}
	if report.Changed {
		t.Fatalf("clean store reported changes: %+v", report)
	}
	if got := len(store.ListProfiles()); got != 1 {
		t.Fatalf("profiles = %d, want 1", got)
	}
}
