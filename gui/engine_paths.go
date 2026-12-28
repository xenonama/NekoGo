package main

import (
	"os"
	"path/filepath"
	"runtime"
)

// platformExeName appends ".exe" on Windows and leaves the bare binary name
// everywhere else (Linux release engines are named xray, mihomo, aether...).
func platformExeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

// platformExeGlob appends the Windows executable suffix to a glob pattern so
// firstEngineGlob matches mihomo* on Linux and mihomo*.exe on Windows.
func platformExeGlob(pattern string) string {
	if runtime.GOOS == "windows" {
		return pattern + ".exe"
	}
	return pattern
}

// binDirName is the PattN-style folder the engine binaries live in,
// next to nekogo.exe: nekogo_core.exe, sing-box.exe, xray.exe,
// sni-spoof.exe, aether.exe (+ its pt\ payload) and the WinDivert
// runtime. Keeping them in bin/ leaves the portable root readable and
// treats every engine the same way.
const binDirName = "bin"

// The bundled sing-box fork was renamed from nekobox_core to nekogo_core.
// The legacy base name stays here for one transition release: existing
// installs, configs and custom core overrides may still point at it.
const (
	coreExeBase       = "nekogo_core"
	legacyCoreExeBase = "nekobox_core"
)

// coreExeCandidates lists the bundled-core file names in preference order:
// the new name first, then the legacy one, each with and without ".exe".
func coreExeCandidates() []string {
	return []string{
		coreExeName(coreExeBase), coreExeBase,
		coreExeName(legacyCoreExeBase), legacyCoreExeBase,
	}
}

// exeDir is the folder holding nekogo.exe, "" when unknown.
func exeDir() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	return filepath.Dir(exe)
}

// engineDirs lists the folders engine binaries are looked up in,
// preferred first: <exeDir>\bin (the shipped layout), then the exe's own
// folder (portable trees and installed copies from before the bin
// folder existed).
func engineDirs() []string {
	dir := exeDir()
	if dir == "" {
		return nil
	}
	return []string{filepath.Join(dir, binDirName), dir}
}

// firstEngineFile returns the first existing candidate among names in
// engineDirs (directory-major: bin/ before the legacy exe folder).
func firstEngineFile(names ...string) (string, bool) {
	return firstFileIn(engineDirs(), names...)
}

// firstEngineGlob returns the first existing file in engineDirs matching a
// filepath.Glob pattern, directory-major. Official releases name the
// binary after the asset (mihomo-windows-amd64-v1.exe), so a prefix glob
// resolves a downloaded engine without asking the user to rename it.
func firstEngineGlob(pattern string) (string, bool) {
	for _, dir := range engineDirs() {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			continue
		}
		for _, c := range matches {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c, true
			}
		}
	}
	return "", false
}

// firstFileIn returns the first existing regular file among names in
// dirs, directory-major.
func firstFileIn(dirs []string, names ...string) (string, bool) {
	for _, dir := range dirs {
		for _, name := range names {
			c := filepath.Join(dir, name)
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c, true
			}
		}
	}
	return "", false
}

// engineInstallDir is where updater-installed engine binaries go:
// <exeDir>\bin (created on install). It is the folder the resolvers
// search first, so an updated core is always the one that runs.
func engineInstallDir() string {
	dir := exeDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, binDirName)
}
