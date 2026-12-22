//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

// blockedAetherIdentityFileNames lists top-level identity files in [dir]
// that exist but cannot be opened for writing by this process — the
// signature of files an elevated run left owned by Administrators.
func blockedAetherIdentityFileNames(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var blocked []string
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
			blocked = append(blocked, e.Name())
		}
	}
	return blocked
}

// aetherIdentityFilesBlocked reports whether one of the aether identity
// files exists but cannot be opened for writing by this process.
func aetherIdentityFilesBlocked(dir string) bool {
	return len(blockedAetherIdentityFileNames(dir)) > 0
}

// recoverBlockedAetherIdentities moves the Aether work directory aside
// when an earlier elevated run left identity files this user cannot open.
// Windows lets the directory's owner rename the directory even when a file
// inside denies access, so the directory is renamed to a sibling backup,
// a fresh directory is created, and every accessible entry is moved back.
// Only the locked files stay untouched in the backup; Aether then
// provisions a fresh accessible identity for the affected protocol. This
// keeps an unelevated connect working without an administrator relaunch
// and without rewriting or deleting the locked files.
func recoverBlockedAetherIdentities(dir string) (backup string, locked []string, err error) {
	locked = blockedAetherIdentityFileNames(dir)
	if len(locked) == 0 {
		return "", nil, nil
	}
	parent := filepath.Dir(dir)
	base := filepath.Base(dir)
	backup = filepath.Join(parent, base+".locked-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := os.Rename(dir, backup); err != nil {
		return "", locked, fmt.Errorf("move locked Aether identity folder aside: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		_ = os.Rename(backup, dir)
		return "", locked, fmt.Errorf("recreate Aether identity folder: %w", err)
	}
	entries, err := os.ReadDir(backup)
	if err != nil {
		return backup, locked, fmt.Errorf("read locked Aether identity backup: %w", err)
	}
	var left []string
	for _, e := range entries {
		src := filepath.Join(backup, e.Name())
		dst := filepath.Join(dir, e.Name())
		if err := os.Rename(src, dst); err != nil {
			left = append(left, e.Name())
		}
	}
	if len(left) == 0 {
		_ = os.Remove(backup)
		backup = ""
	}
	return backup, locked, nil
}

// prepareAetherIdentityDir repairs what it can, then recovers a folder
// still blocked by an Administrators-owned identity file by moving the
// locked files into a sibling backup and leaving a clean, writable work
// directory behind. It runs at startup so no normal connect, scan or key
// renewal needs an administrator relaunch.
func prepareAetherIdentityDir(dir string) (string, []string, error) {
	repairAetherIdentityACLs(dir)
	return recoverBlockedAetherIdentities(dir)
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
