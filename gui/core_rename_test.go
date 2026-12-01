package main

// Tests for the bundled-core rename nekobox_core -> nekogo_core. The old
// name stays supported for one transition release: existing configs point
// at it, the startup reaper must still find a stray old process, and
// releases may still publish either asset name.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCorePathAliasMapsBothDirections(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{filepath.Join(dir, "nekobox_core.exe"), filepath.Join(dir, "nekogo_core.exe"), true},
		{filepath.Join(dir, "nekogo_core.exe"), filepath.Join(dir, "nekobox_core.exe"), true},
		{filepath.Join(dir, "nekobox_core"), filepath.Join(dir, "nekogo_core.exe"), true},
		{filepath.Join(dir, "sing-box.exe"), "", false},
		{filepath.Join(dir, "custom.exe"), "", false},
	}
	for _, tc := range cases {
		got, ok := corePathAlias(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("corePathAlias(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestResolveCoreFallsBackToRenamedSibling(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "nekobox_core.exe")
	newPath := filepath.Join(dir, "nekogo_core.exe")
	if err := os.WriteFile(newPath, []byte("core"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewSingBoxManager(oldPath, make(chan LogEntry, 8))
	got, err := m.resolveCore()
	if err != nil {
		t.Fatalf("resolveCore: %v", err)
	}
	if got != newPath {
		t.Fatalf("resolveCore = %q, want the renamed sibling %q", got, newPath)
	}
}

func TestOrphanReaperKnowsBothCoreNames(t *testing.T) {
	var newName, oldName bool
	for _, name := range orphanImageNames {
		switch name {
		case "nekogo_core.exe":
			newName = true
		case "nekobox_core.exe":
			oldName = true
		}
	}
	if !newName || !oldName {
		t.Fatalf("orphanImageNames = %v, want both core names", orphanImageNames)
	}
}

func TestPickForkCoreAssetAcceptsBothNames(t *testing.T) {
	both := []ghAsset{{Name: "nekogo_core.exe"}, {Name: "nekobox_core.exe"}}
	if got := pickForkCoreAsset(both); got == nil || got.Name != "nekogo_core.exe" {
		t.Fatalf("pickForkCoreAsset(both) = %v, want the new name first", got)
	}
	legacy := []ghAsset{{Name: "NEKOBOX_CORE.EXE"}}
	if got := pickForkCoreAsset(legacy); got == nil || got.Name != "NEKOBOX_CORE.EXE" {
		t.Fatalf("pickForkCoreAsset(legacy) = %v, want the old asset", got)
	}
	if got := pickForkCoreAsset([]ghAsset{{Name: "nekogo.exe"}}); got != nil {
		t.Fatalf("pickForkCoreAsset(unrelated) = %v, want nil", got)
	}
	if got := filepath.Base(forkCoreInstallPath()); got != coreExeName(coreExeBase) {
		t.Fatalf("forkCoreInstallPath basename = %q, want %q", got, coreExeName(coreExeBase))
	}
}
