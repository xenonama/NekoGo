package main

// Feature 43/44 app wiring: kill-switch APIs, elevated-helper status and
// startup reconciliation. The actual firewall work lives in killswitch.go;
// this file routes it either directly (elevated GUI) or through the
// authenticated elevated helper process, and records every action in the
// audit trail.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func nowUTC() time.Time { return time.Now().UTC() }

type PrivilegeStatus struct {
	Platform        string `json:"platform"`
	Elevated        bool   `json:"elevated"`
	HelperConnected bool   `json:"helperConnected"`
	HelperPID       int    `json:"helperPid,omitempty"`
	PrivilegeSplit  bool   `json:"privilegeSplit"`
	KillSwitch      bool   `json:"killSwitch"`
	Armed           bool   `json:"armed"`
	AuditEntries    int    `json:"auditEntries"`
	Note            string `json:"note,omitempty"`
}

// killSwitchIsElevated is a test seam; production asks Windows.
var killSwitchIsElevated = func() bool {
	if runtime.GOOS != "windows" {
		return false
	}
	elevated, err := guiElevated()
	return err == nil && elevated
}

func (a *App) killSwitchStatePath() string {
	if a == nil || a.store == nil {
		return ""
	}
	return filepath.Join(a.store.Dir(), "killswitch-state.json")
}

func (a *App) killSwitchAuditPath() string { return a.auditPath() }

// killSwitchEngineExes enumerates the tunnel/helper executables the armed
// firewall must allow outbound: every configured override plus the shipped
// engine names resolved next to the executable.
func (a *App) killSwitchEngineExes(settings Settings) []string {
	var exes []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			exes = append(exes, p)
		}
	}
	for _, p := range []string{
		settings.CorePath, settings.UpstreamCorePath, settings.XrayPath,
		settings.MihomoPath, settings.AetherPath, settings.TorPath,
	} {
		add(p)
	}
	names := []string{
		"nekogo_core.exe", "nekobox_core.exe", "sing-box.exe", "xray.exe",
		"mihomo.exe", "aether.exe", "psiphon.exe", "tor.exe",
		"snowflake-client.exe", "sni-spoof.exe", "nekogo_core", "sing-box",
		"xray", "mihomo", "aether", "tor",
	}
	for _, dir := range engineDirs() {
		for _, name := range names {
			p := filepath.Join(dir, name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				add(p)
			}
		}
	}
	return cleanExeList(exes)
}

// runKillSwitchOp executes op directly when we are elevated (or already
// inside the helper), otherwise through the authenticated elevated helper.
func (a *App) runKillSwitchOp(op string, exes []string) (json.RawMessage, error) {
	state := a.killSwitchStatePath()
	audit := a.killSwitchAuditPath()
	if os.Getenv("NEKOGO_HELPER_MODE") == "1" || killSwitchIsElevated() {
		var result any
		var err error
		switch op {
		case "killswitch_enable":
			result, err = killSwitchEnable(state, audit, exes)
		case "killswitch_disable":
			err = killSwitchDisable(state, audit)
			if err == nil {
				result, err = killSwitchQuery(state, audit)
			}
		case "killswitch_status":
			result, err = killSwitchQuery(state, audit)
		case "killswitch_test":
			result = killSwitchSelfTest(state, audit)
		default:
			err = fmt.Errorf("unknown kill switch operation %q", op)
		}
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(result)
		return raw, err
	}
	cli := currentHelper()
	if cli == nil {
		var err error
		cli, err = ensureElevatedHelper()
		if err != nil {
			return nil, err
		}
	}
	return cli.killSwitchOp(op, state, audit, exes)
}

func (a *App) killSwitchOpStatus(op string, exes []string) (KillSwitchStatus, error) {
	raw, err := a.runKillSwitchOp(op, exes)
	if err != nil {
		return KillSwitchStatus{}, err
	}
	var st KillSwitchStatus
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &st); err != nil {
			return KillSwitchStatus{}, err
		}
	}
	return st, nil
}

// KillSwitchStatus reports the live OS firewall state against the persisted
// armed state (including whether engine allow rules are still present).
func (a *App) KillSwitchStatus() (KillSwitchStatus, error) {
	return a.killSwitchOpStatus("killswitch_status", nil)
}

// SetKillSwitch arms or disarms the fail-closed kill switch. Arming saves the
// prior outbound policy before blocking; disarming restores it. The setting
// and armed state persist across restarts/crashes, so an engine crash leaves
// traffic blocked until the user explicitly disables it.
func (a *App) SetKillSwitch(enabled bool) (KillSwitchStatus, error) {
	settings := a.store.GetSettings()
	exes := a.killSwitchEngineExes(settings)
	op := "killswitch_disable"
	if enabled {
		op = "killswitch_enable"
	}
	st, err := a.killSwitchOpStatus(op, exes)
	a.recordAudit("killswitch_toggle", fmt.Sprintf("enabled=%v", enabled), err)
	if err != nil {
		return KillSwitchStatus{}, err
	}
	s := settings
	s.KillSwitch = enabled
	if err := a.SaveSettings(s); err != nil {
		return KillSwitchStatus{}, err
	}
	return st, nil
}

// KillSwitchSelfTest is the UI's Test button: it proves the OS firewall is
// armed and every engine has an allow rule, rather than trusting the toggle.
func (a *App) KillSwitchSelfTest() KillSwitchTestResult {
	res := KillSwitchTestResult{TestedAt: timeNowRFC3339()}
	raw, err := a.runKillSwitchOp("killswitch_test", nil)
	if err != nil {
		res.OK = false
		res.Checks = []KillSwitchCheck{{Name: "helper", OK: false, Detail: err.Error()}}
		a.recordAudit("killswitch_selftest", "failed", err)
		return res
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		res.OK = false
		res.Checks = []KillSwitchCheck{{Name: "decode", OK: false, Detail: err.Error()}}
		return res
	}
	return res
}

// EnsureElevatedHelper starts (UAC) and authenticates the elevated helper
// used for the kill switch and split TUN/WinDivert privileges.
func (a *App) EnsureElevatedHelper() (PrivilegeStatus, error) {
	if killSwitchIsElevated() {
		return a.PrivilegeStatus(), nil
	}
	if currentHelper() == nil {
		if _, err := ensureElevatedHelper(); err != nil {
			a.recordAudit("helper_start", "ensure elevated helper", err)
			return a.PrivilegeStatus(), err
		}
		a.recordAudit("helper_start", "elevated helper connected", nil)
	}
	return a.PrivilegeStatus(), nil
}

// PrivilegeStatus reports the elevation/helper split state for the audit view.
func (a *App) PrivilegeStatus() PrivilegeStatus {
	st := PrivilegeStatus{
		Platform: runtime.GOOS,
		Elevated: killSwitchIsElevated(),
	}
	if st.Elevated {
		st.Platform += " (elevated)"
	}
	helperMu.Lock()
	cli := activeHelper
	helperMu.Unlock()
	if cli != nil {
		st.HelperConnected = true
		st.HelperPID = cli.pid
	}
	if a != nil && a.store != nil {
		s := a.store.GetSettings()
		st.PrivilegeSplit = s.PrivilegeSplit
		st.KillSwitch = s.KillSwitch
		if ks, _ := killSwitchReadState(a.killSwitchStatePath()); ks.Armed {
			st.Armed = true
		}
		st.AuditEntries = len(readAuditFile(a.auditPath(), 500))
	}
	if !st.Elevated && !st.HelperConnected {
		st.Note = "GUI runs unelevated; TUN/WinDivert and firewall operations ask for the elevated helper (UAC) on demand."
	}
	return st
}

// rearmKillSwitchOnConnect converges the armed rules to the current engine
// list right before a session starts. Failure is logged but never silently
// disarms: the block stays fail-closed.
func (a *App) rearmKillSwitchOnConnect(settings Settings) error {
	if !settings.KillSwitch {
		return nil
	}
	exes := a.killSwitchEngineExes(settings)
	if _, err := a.runKillSwitchOp("killswitch_enable", exes); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("kill switch: re-arm on connect failed: %v", err))
		a.recordAudit("killswitch_connect_rearm", "connect", err)
		return err
	}
	a.recordAudit("killswitch_connect_rearm", fmt.Sprintf("%d engine rule(s)", len(exes)), nil)
	return nil
}

// EnsureHelperForConnect starts/authenticates the elevated helper for the
// privilege split, reporting whether it is ready.
func (a *App) EnsureHelperForConnect() bool {
	if killSwitchIsElevated() {
		return true
	}
	if currentHelper() != nil {
		return true
	}
	if _, err := ensureElevatedHelper(); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("elevated helper unavailable: %v", err))
		a.recordAudit("helper_start", "connect", err)
		return false
	}
	a.recordAudit("helper_start", "elevated helper connected for connect", nil)
	return true
}

// reconcileKillSwitchOnStartup applies the persisted kill-switch setting to
// the OS firewall on launch. An armed state survives crashes, so startup
// either converges engine rules or restores the prior policy when the user
// turned the setting off.
func (a *App) reconcileKillSwitchOnStartup() {
	if a == nil || a.store == nil {
		return
	}
	settings := a.store.GetSettings()
	st, hasState := killSwitchReadState(a.killSwitchStatePath())
	switch {
	case settings.KillSwitch:
		// Fail-closed: startup must re-arm, not clear, if arming fails.
		if err := a.rearmKillSwitchOnConnect(settings); err != nil {
			a.emitLog("gui", "warn", fmt.Sprintf("kill switch: startup re-arm failed (armed firewall state, if any, is kept): %v", err))
		}
	case hasState && st.Armed:
		// Toggle was switched off (possibly before a crash): disarm.
		if _, err := a.runKillSwitchOp("killswitch_disable", nil); err != nil {
			a.emitLog("gui", "warn", fmt.Sprintf("kill switch: stored armed state could not be cleared on startup: %v", err))
			a.recordAudit("killswitch_startup_reconcile", "disable stored state", err)
		} else {
			a.recordAudit("killswitch_startup_reconcile", "cleared stored armed state", nil)
		}
	}
}

func timeNowRFC3339() string {
	return nowUTC().Format("2006-01-02T15:04:05Z07:00")
}
