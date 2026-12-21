//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// Aether hardens the identity files it writes with a protected DACL that
// names only OWNER RIGHTS, SYSTEM and the Administrators group:
//
//	D:PAI(A;;FA;;;OW)(A;;FA;;;SY)(A;;FA;;;BA)
//
// Windows makes BUILTIN\Administrators the owner of a file created by an
// elevated process. After NekoGo (or aether.exe started from an elevated
// NekoGo) writes one of those files, the ordinary user's token — where
// Administrators is deny-only under UAC — has no ACE to open it. A later
// unelevated connect then dies inside aether.exe with
// "io: Access is denied. (os error 5)" before it prints anything about
// the tunnel.
//
// The repair adds an explicit FullControl ACE for the logged-in user to
// the same protected DACL: the identity stays owner/system/admin-only,
// and the user who owns this profile can always use it. A file owned by
// Administrators needs an elevated process to change its DACL; NekoGo
// repairs those at startup and around every aether.exe run while it is
// elevated. A restricted file the user owns can be repaired even without
// elevation.
const aetherIdentityDACLTemplate = "D:PAI(A;;FA;;;OW)(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;%s)"

// aetherIdentityFile reports whether name is one of the identity/state
// files aether.exe writes at the top of its work directory (aether.toml,
// aether-masque.toml, aether-wg.toml, aether-*-lastconn.toml,
// aether-*-secondary.toml).
func aetherIdentityFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "aether") && strings.HasSuffix(lower, ".toml")
}

// currentUserSIDString returns the SID of the user this process runs as.
func currentUserSIDString() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	if user.User.Sid == nil {
		return "", fmt.Errorf("current user has no SID")
	}
	return user.User.Sid.String(), nil
}

// grantAetherFileUserAccess rewrites the protected DACL of [path] to the
// aether default plus an explicit FullControl ACE for [sid].
func grantAetherFileUserAccess(path, sid string) error {
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf(aetherIdentityDACLTemplate, sid))
	if err != nil {
		return fmt.Errorf("aether identity DACL: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("aether identity DACL: %w", err)
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil,
	)
}

// aetherFileGrantsUser reports whether [path] already grants [sid] access
// through an explicit ACE, or through OWNER RIGHTS while [sid] owns it.
// Reading the DACL succeeds while elevated; an unelevated user can read it
// only on a file they can open.
func aetherFileGrantsUser(path, sid string) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return false
	}
	sddl := sd.String()
	if strings.Contains(sddl, ";"+sid+")") {
		return true
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false
	}
	return owner.String() == sid && strings.Contains(sddl, ";;;OW)")
}

// repairAetherIdentityACLs grants the logged-in user FullControl on the
// top-level aether identity files in [dir]. Files that already grant the
// user access are left untouched, so the ACLs the core wrote are not
// rewritten on every spawn. Best effort: a failure (for example an
// Administrators-owned file when not elevated) leaves the file as it was.
func repairAetherIdentityACLs(dir string) {
	if dir == "" {
		return
	}
	sid, err := currentUserSIDString()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !aetherIdentityFile(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if aetherFileGrantsUser(path, sid) {
			continue
		}
		_ = grantAetherFileUserAccess(path, sid)
	}
}

// repairAetherIdentityACLsAfterRun keeps repairing while an elevated
// aether.exe child is alive: the engine writes identity and last-connection
// files before and during the run, after a one-shot repair would already
// have happened. It only spawns the watcher while NekoGo is elevated (an
// unelevated aether.exe creates files the same user already owns); the
// reaper runs the final repair before [done] closes.
func repairAetherIdentityACLsAfterRun(dir string, done <-chan struct{}) {
	if dir == "" {
		return
	}
	if elevated, err := guiElevated(); err != nil || !elevated {
		return
	}
	repairAetherIdentityACLs(dir)
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				repairAetherIdentityACLs(dir)
			}
		}
	}()
}

// aetherIdentityFilesBlocked reports whether one of the aether identity
// files exists but cannot be opened for writing by this process — the
// signature of a file an elevated run left owned by Administrators. Connect
// uses it to turn the core's bare "Access is denied" into an actionable
// elevation prompt: an elevated NekoGo repairs the ACL at startup.
func aetherIdentityFilesBlocked(dir string) bool {
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || !aetherIdentityFile(e.Name()) {
			continue
		}
		f, err := os.OpenFile(filepath.Join(dir, e.Name()), os.O_RDWR, 0)
		if err == nil {
			_ = f.Close()
			continue
		}
		if os.IsPermission(err) {
			return true
		}
	}
	return false
}

// wrapAetherIdentityAccessError annotates a core start failure whose
// cause is an identity file locked to an elevated run. The wording
// "requires administrator rights" is what the frontend matches to offer
// the RelaunchAsAdmin handoff, so it must stay verbatim.
func wrapAetherIdentityAccessError(err error, dir string) error {
	if err == nil || !aetherIdentityFilesBlocked(dir) {
		return err
	}
	return fmt.Errorf("%w (an Aether identity file is locked to an elevated run; this requires administrator rights once to repair its permissions)", err)
}
