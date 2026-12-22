//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// TestGrantAetherFileUserAccessAddsCurrentUserACE — the repair must add
// an explicit FullControl ACE for the logged-in user to aether's own
// protected DACL (owner rights + SYSTEM + Administrators) without dropping
// any of aether's entries and without unprotecting the DACL.
func TestGrantAetherFileUserAccessAddsCurrentUserACE(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aether-wg.toml")
	if err := os.WriteFile(path, []byte("device_id = \"test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sid, err := currentUserSIDString()
	if err != nil {
		t.Skipf("current user SID unavailable: %v", err)
	}
	if err := grantAetherFileUserAccess(path, sid); err != nil {
		t.Fatalf("grantAetherFileUserAccess: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	sddl := sd.String()
	if !strings.Contains(sddl, ";"+sid+")") {
		t.Fatalf("DACL does not grant the current user %s: %s", sid, sddl)
	}
	for _, want := range []string{"D:P", ";OW)", ";SY)", ";BA)"} {
		if !strings.Contains(sddl, want) {
			t.Fatalf("DACL lost aether entry %q: %s", want, sddl)
		}
	}
	if err := os.WriteFile(path, []byte("device_id = \"updated\"\n"), 0o600); err != nil {
		t.Fatalf("repaired identity not writable: %v", err)
	}
}

func TestAetherIdentityFileFilter(t *testing.T) {
	for _, name := range []string{"aether-wg.toml", "aether-masque.toml", "aether-masque-lastconn.toml", "Aether.toml"} {
		if !aetherIdentityFile(name) {
			t.Errorf("aetherIdentityFile(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"psiphon-servers.txt", "psiphon_servers.dat", "aether-wg.toml.previous", "aether-wg.toml.tmp"} {
		if aetherIdentityFile(name) {
			t.Errorf("aetherIdentityFile(%q) = true, want false", name)
		}
	}
}

func TestAetherIdentityFilesBlockedFalseForWritableDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aether-wg.toml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if aetherIdentityFilesBlocked(dir) {
		t.Fatal("writable identity file reported as blocked")
	}
	if aetherIdentityFilesBlocked(filepath.Join(dir, "missing")) {
		t.Fatal("missing dir reported as blocked")
	}
}

// setRestrictiveAetherDACL replaces path's DACL with a protected one that
// names only SYSTEM and Administrators, the shape left by an elevated
// Aether run. Leaving out OWNER RIGHTS lets the test simulate the access
// denial for its owner too; the owner keeps implicit WRITE_DAC, so the
// repair can still be exercised without elevation.
func setRestrictiveAetherDACL(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		t.Fatalf("set restrictive DACL: %v", err)
	}
}

func TestAetherIdentityACLRepairRestoresAccessWithoutChangingContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aether-wg.toml")
	content := []byte("device_id = \"test\"\n[interface]\nprivate_key = \"secret\"\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	setRestrictiveAetherDACL(t, path)
	t.Cleanup(func() {
		if sid, err := currentUserSIDString(); err == nil {
			_ = grantAetherFileUserAccess(path, sid)
		}
	})

	if !aetherIdentityFilesBlocked(dir) {
		t.Fatal("restricted identity file was not reported as blocked")
	}
	base := errors.New("aether engine exited during startup: exit status 1")
	wrapped := wrapAetherIdentityAccessError(base, dir)
	if !errors.Is(wrapped, base) {
		t.Fatalf("wrapped error lost the original: %v", wrapped)
	}
	for _, want := range []string{"Aether identity file", "requires administrator rights"} {
		if !strings.Contains(wrapped.Error(), want) {
			t.Fatalf("wrapped error = %q, want %q", wrapped, want)
		}
	}

	repairAetherIdentityACLs(dir)

	if aetherIdentityFilesBlocked(dir) {
		t.Fatal("identity file still blocked after repair")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read repaired identity: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatal("repair changed the identity contents")
	}
	sid, err := currentUserSIDString()
	if err != nil {
		t.Fatal(err)
	}
	if !aetherFileGrantsUser(path, sid) {
		t.Fatalf("repaired ACL does not grant the current user %s", sid)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("repaired identity not writable: %v", err)
	}
}

// When an Administrators-owned identity file cannot be repaired without
// elevation, the work folder must still become usable: the locked file is
// left untouched in a sibling backup and every accessible entry moves into
// a fresh work directory so Aether can provision a new identity without an
// administrator relaunch.
func TestRecoverBlockedAetherIdentitiesMovesLockedFileAside(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "aether")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockedContent := []byte("device_id = \"locked\"\n")
	masqueContent := []byte("device_id = \"masque\"\n")
	listContent := []byte("list entry\n")
	lockedPath := filepath.Join(dir, "aether-wg.toml")
	masquePath := filepath.Join(dir, "aether-masque.toml")
	listPath := filepath.Join(dir, "psiphon-servers.txt")
	for path, body := range map[string][]byte{lockedPath: lockedContent, masquePath: masqueContent, listPath: listContent} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setRestrictiveAetherDACL(t, lockedPath)
	t.Cleanup(func() {
		if sid, err := currentUserSIDString(); err == nil {
			for _, p := range []string{lockedPath, filepath.Join(dir, "aether-wg.toml")} {
				_ = grantAetherFileUserAccess(p, sid)
			}
		}
	})
	if !aetherIdentityFilesBlocked(dir) {
		t.Fatal("restricted identity file was not reported as blocked")
	}

	backup, locked, err := recoverBlockedAetherIdentities(dir)
	if err != nil {
		t.Fatalf("recoverBlockedAetherIdentities: %v", err)
	}
	if len(locked) != 1 || locked[0] != "aether-wg.toml" {
		t.Fatalf("locked = %v, want [aether-wg.toml]", locked)
	}
	if backup == "" {
		t.Fatal("backup path is empty; locked file was not preserved")
	}
	if _, err := os.Stat(filepath.Join(dir, "aether-wg.toml")); !os.IsNotExist(err) {
		t.Fatalf("locked identity still in active work dir (stat err = %v)", err)
	}
	if aetherIdentityFilesBlocked(dir) {
		t.Fatal("active work dir is still blocked after recovery")
	}
	for path, want := range map[string][]byte{masquePath: masqueContent, listPath: listContent} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read preserved file %s: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("preserved file %s changed", path)
		}
	}
	backedUp := filepath.Join(backup, "aether-wg.toml")
	if info, err := os.Stat(backedUp); err != nil {
		t.Fatalf("locked file missing from backup: %v", err)
	} else if info.Size() != int64(len(lockedContent)) {
		t.Fatalf("backed-up locked file size = %d, want %d", info.Size(), len(lockedContent))
	}
	if sid, err := currentUserSIDString(); err == nil {
		if err := grantAetherFileUserAccess(backedUp, sid); err != nil {
			t.Fatalf("restore backup access for content check: %v", err)
		}
	}
	if got, err := os.ReadFile(backedUp); err != nil {
		t.Fatalf("read backed-up locked file: %v", err)
	} else if !bytes.Equal(got, lockedContent) {
		t.Fatal("backed-up locked identity contents changed")
	}
	// Aether must be able to provision a fresh identity at the active path.
	if err := os.WriteFile(filepath.Join(dir, "aether-wg.toml"), []byte("device_id = \"fresh\"\n"), 0o600); err != nil {
		t.Fatalf("write fresh identity in recovered dir: %v", err)
	}
}

func TestAetherIdentityACLRepairSkipsFilesAlreadyGrantingUser(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aether-masque.toml")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sid, err := currentUserSIDString()
	if err != nil {
		t.Skipf("current user SID unavailable: %v", err)
	}
	custom := fmt.Sprintf("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;%s)(A;;FR;;;WD)", sid)
	sd, err := windows.SecurityDescriptorFromString(custom)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil); err != nil {
		t.Fatalf("set custom DACL: %v", err)
	}
	readSDDL := func() string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("GetNamedSecurityInfo: %v", err)
		}
		return sd.String()
	}
	before := readSDDL()
	repairAetherIdentityACLs(dir)
	if after := readSDDL(); after != before {
		t.Fatalf("repair rewrote an ACL that already granted the user access:\nbefore: %s\nafter:  %s", before, after)
	}
}

// A locked Aether identity file must return the elevation phrase the
// frontend matches, persist the requested profile so --connect resumes it,
// and not pick up a second TUN hint on top of the identity remedy.
func TestConnectPersistsRequestedProfileForLockedAetherIdentity(t *testing.T) {
	withElevated(t, false)
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings()
	s.TunEnabled = false
	s.SystemProxy = false
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	p, err := store.SaveProfile(*fakeAetherProfile())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, make(chan LogEntry, 64))
	app.coreStarter = func(*Profile, Settings) error {
		return errors.New("aether engine exited during startup: exit status 1 (an Aether identity file is locked to an elevated run; this requires administrator rights once to repair its permissions)")
	}
	err = app.Connect(p.ID)
	if err == nil {
		t.Fatal("Connect = nil, want the locked identity error")
	}
	if !strings.Contains(err.Error(), "requires administrator rights") {
		t.Fatalf("Connect error = %q, want the phrase the frontend turns into a relaunch", err)
	}
	if strings.Contains(err.Error(), "TUN needs") {
		t.Fatalf("identity error picked up a TUN hint: %v", err)
	}
	if got := app.store.GetSettings().ActiveProfileID; got != p.ID {
		t.Fatalf("active profile = %q, want %q for the elevated resume", got, p.ID)
	}
}
