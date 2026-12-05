package main

import "testing"

// The tray and the Servers rail share this ordering: successful connects
// first, then the most recent connect, then name, then ID.
func TestRankProfilesByUsage(t *testing.T) {
	profiles := []Profile{
		{ID: "a", Name: "Alpha", ConnectCount: 2, LastConnectedAt: "2026-01-02T00:00:00Z"},
		{ID: "b", Name: "Bravo", ConnectCount: 5, LastConnectedAt: "2025-01-01T00:00:00Z"},
		{ID: "c", Name: "Charlie", ConnectCount: 2, LastConnectedAt: "2026-02-02T00:00:00Z"},
		{ID: "d", Name: "delta", ConnectCount: 0, LastConnectedAt: "2026-03-01T00:00:00Z"},
		{ID: "e", Name: "Echo", ConnectCount: 0},
		{ID: "f", Name: "echo", ConnectCount: 0},
		// Same instant class as "a" but a local offset: string ordering
		// would put it after "a", instant ordering puts it before.
		{ID: "h", Name: "Hotel", ConnectCount: 2, LastConnectedAt: "2026-01-01T23:00:00-05:00"},
	}
	got := rankProfilesByUsage(profiles)
	want := []string{"b", "c", "h", "a", "d", "e", "f"}
	if len(got) != len(want) {
		t.Fatalf("ranked %d profiles, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("rank[%d] = %q, want %q (full order %v)", i, got[i].ID, want[i], ids(got))
		}
	}
	if profiles[0].ID != "a" {
		t.Fatalf("rankProfilesByUsage mutated its input: first id %q", profiles[0].ID)
	}
}

func ids(profiles []Profile) []string {
	out := make([]string, len(profiles))
	for i, p := range profiles {
		out[i] = p.ID
	}
	return out
}

// ConnectCount is runtime state: it must survive a runtime-state round trip
// and a stale profile save, but never leak into the durable config payload.
func TestConnectCountRuntimeState(t *testing.T) {
	p := Profile{ID: "p", Name: "node", ConnectCount: 7, LastConnectedAt: "2026-01-02T03:04:05Z"}
	r := profileRuntime(p)
	if r.ConnectCount != 7 {
		t.Fatalf("profileRuntime count = %d, want 7", r.ConnectCount)
	}
	var applied Profile
	r.apply(&applied)
	if applied.ConnectCount != 7 {
		t.Fatalf("apply count = %d, want 7", applied.ConnectCount)
	}
	if durableProfile(p).ConnectCount != 0 {
		t.Fatal("durableProfile leaked ConnectCount into config.json")
	}
	merged := mergeProfileRuntime(Profile{ID: "p", Name: "node"}, p)
	if merged.ConnectCount != 7 {
		t.Fatalf("mergeProfileRuntime count = %d, want 7", merged.ConnectCount)
	}
}
