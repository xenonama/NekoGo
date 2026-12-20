package main

// Feature 43: fail-closed kill switch. Traffic is blocked at the Windows
// Firewall (the built-in WFP policy provider) for every profile while the
// switch is armed; only the tunnel engines (and the OS service host that
// carries DHCP/DNS plumbing) are allowed outbound. The previous outbound
// policy is saved before arming and restored on explicit disable.
//
// Because the block lives in the OS firewall, an engine crash or even a GUI
// crash leaves the block in place (fail-closed). The next GUI start reconciles
// the persisted state: armed + setting on keeps the block, setting off or an
// explicit Disconnect restores the previous policy.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type killSwitchState struct {
	Armed         bool     `json:"armed"`
	EnabledAt     string   `json:"enabledAt,omitempty"`
	PriorProfiles []int    `json:"priorProfiles,omitempty"` // Domain, Private, Public outbound action (0 block, 1 allow)
	EngineExes    []string `json:"engineExes,omitempty"`
}

type KillSwitchStatus struct {
	Armed           bool     `json:"armed"`
	EnabledAt       string   `json:"enabledAt,omitempty"`
	ProfilesBlocked bool     `json:"profilesBlocked"`
	OutboundActions []int    `json:"outboundActions"`
	RuleCount       int      `json:"ruleCount"`
	EngineExes      []string `json:"engineExes,omitempty"`
	MissingRules    []string `json:"missingRules,omitempty"`
}

type KillSwitchCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type KillSwitchTestResult struct {
	OK       bool              `json:"ok"`
	Checks   []KillSwitchCheck `json:"checks"`
	TestedAt string            `json:"testedAt"`
}

type killSwitchFirewallView struct {
	Profiles []int    `json:"profiles"`
	Programs []string `json:"programs"`
}

// killSwitchRunner executes one PowerShell script and returns its stdout.
// A test replaces it to inspect generated scripts without touching Windows
// Firewall.
var killSwitchRunner = runPowerShellEncoded

func killSwitchScriptRun(script string) (string, error) {
	return killSwitchRunner(script)
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func killSwitchQueryFirewall() (killSwitchFirewallView, error) {
	script := `
$fw = New-Object -ComObject HNetCfg.FwPolicy2
$profiles = @([int]$fw.DefaultOutboundAction(1), [int]$fw.DefaultOutboundAction(2), [int]$fw.DefaultOutboundAction(4))
$programs = @()
$rules = @(Get-NetFirewallRule -Group 'NekoGo Kill Switch' -ErrorAction SilentlyContinue | Where-Object { $_.Enabled -eq 'True' })
foreach ($r in $rules) {
  $af = $r | Get-NetFirewallApplicationFilter -ErrorAction SilentlyContinue
  if ($af -and $af.Program) { $programs += [string]$af.Program }
}
@{ profiles = $profiles; programs = $programs } | ConvertTo-Json -Compress -Depth 4
`
	out, err := killSwitchScriptRun(script)
	if err != nil {
		return killSwitchFirewallView{}, err
	}
	var view killSwitchFirewallView
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &view); err != nil {
		return killSwitchFirewallView{}, fmt.Errorf("parse firewall state: %w (output %q)", err, strings.TrimSpace(out))
	}
	return view, nil
}

func killSwitchReadState(path string) (killSwitchState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return killSwitchState{}, false
	}
	var st killSwitchState
	if json.Unmarshal(data, &st) != nil {
		return killSwitchState{}, false
	}
	return st, true
}

func killSwitchWriteState(path string, st killSwitchState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeJSONAtomic(path, data)
}

func killSwitchRemoveRulesScript() string {
	return `Get-NetFirewallRule -Group 'NekoGo Kill Switch' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction SilentlyContinue`
}

func killSwitchAddRulesScript(exes []string) string {
	var b strings.Builder
	b.WriteString(killSwitchRemoveRulesScript() + "\n")
	for _, exe := range exes {
		if strings.TrimSpace(exe) == "" {
			continue
		}
		name := filepath.Base(exe)
		fmt.Fprintf(&b, "New-NetFirewallRule -DisplayName %s -Group 'NekoGo Kill Switch' -Direction Outbound -Action Allow -Program %s -Profile Any -ErrorAction Stop | Out-Null\n",
			psQuote("NekoGo Kill Switch: "+name), psQuote(exe))
	}
	// Services host (DNS client, DHCP): without these, Windows cannot renew
	// the lease or resolve names for the core's direct dials on some setups.
	b.WriteString(`$svc = Join-Path $env:SystemRoot 'System32\svchost.exe'` + "\n")
	b.WriteString("New-NetFirewallRule -DisplayName 'NekoGo Kill Switch: svchost.exe' -Group 'NekoGo Kill Switch' -Direction Outbound -Action Allow -Program $svc -Profile Any -ErrorAction SilentlyContinue | Out-Null\n")
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	return b.String()
}

func killSwitchSetProfilesScript(actions []int) (string, error) {
	names := []string{"Domain", "Private", "Public"}
	if len(actions) != 3 {
		return "", fmt.Errorf("expected 3 profile actions, got %d", len(actions))
	}
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	for i, act := range actions {
		word := "Allow"
		if act == 0 {
			word = "Block"
		}
		fmt.Fprintf(&b, "Set-NetFirewallProfile -Profile %s -DefaultOutboundAction %s -ErrorAction Stop\n", names[i], word)
	}
	return b.String(), nil
}

func killSwitchEnable(statePath, auditPath string, exes []string) (KillSwitchStatus, error) {
	exes = cleanExeList(exes)
	prior, existed := killSwitchReadState(statePath)
	fw, err := killSwitchQueryFirewall()
	if err != nil {
		return KillSwitchStatus{}, fmt.Errorf("kill switch: read firewall policy: %w", err)
	}
	if !existed || !prior.Armed {
		prior = killSwitchState{
			Armed:         true,
			EnabledAt:     time.Now().UTC().Format(time.RFC3339),
			PriorProfiles: append([]int(nil), fw.Profiles...),
			EngineExes:    exes,
		}
		// Persist the previous policy BEFORE changing it, so a crash between
		// steps still lets the next launch restore exactly what was there.
		if err := killSwitchWriteState(statePath, prior); err != nil {
			return KillSwitchStatus{}, fmt.Errorf("kill switch: save previous policy: %w", err)
		}
	} else {
		// Already armed from an earlier run/crash: keep the original prior
		// policy and just converge rules to the current engine list.
		prior.EngineExes = exes
		if err := killSwitchWriteState(statePath, prior); err != nil {
			return KillSwitchStatus{}, fmt.Errorf("kill switch: update state: %w", err)
		}
	}

	// Rules first, then the default-block policy. A failure at any point
	// rolls back so a half-configured firewall is never left behind.
	if _, err := killSwitchScriptRun(killSwitchAddRulesScript(exes)); err != nil {
		_ = killSwitchWriteState(statePath, killSwitchState{})
		_ = os.Remove(statePath)
		appendAuditFile(auditPath, HelperAuditEntry{Actor: auditActor(auditPath), Action: "killswitch_enable", Detail: "add allow rules", OK: false, Error: err.Error()})
		return KillSwitchStatus{}, fmt.Errorf("kill switch: add rules: %w", err)
	}
	blockScript, _ := killSwitchSetProfilesScript([]int{0, 0, 0})
	if _, err := killSwitchScriptRun(blockScript); err != nil {
		// Restore whatever policy existed before, and drop our rules.
		if len(prior.PriorProfiles) == 3 {
			if restore, rerr := killSwitchSetProfilesScript(prior.PriorProfiles); rerr == nil {
				_, _ = killSwitchScriptRun(restore)
			}
		}
		_, _ = killSwitchScriptRun(killSwitchRemoveRulesScript())
		_ = os.Remove(statePath)
		appendAuditFile(auditPath, HelperAuditEntry{Actor: auditActor(auditPath), Action: "killswitch_enable", Detail: "block outbound policy", OK: false, Error: err.Error()})
		return KillSwitchStatus{}, fmt.Errorf("kill switch: block outbound: %w", err)
	}
	appendAuditFile(auditPath, HelperAuditEntry{
		Actor:  auditActor(auditPath),
		Action: "killswitch_enable",
		Detail: fmt.Sprintf("blocked outbound except %d engine rule(s); prior=%v", len(exes)+1, prior.PriorProfiles),
		OK:     true,
	})
	return killSwitchQuery(statePath, auditPath)
}

// auditActor is "helper" when running inside the elevated helper process.
func auditActor(path string) string {
	if os.Getenv("NEKOGO_HELPER_MODE") == "1" {
		return "helper"
	}
	return "gui"
}

func cleanExeList(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range in {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		key := strings.ToLower(e)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}

func killSwitchDisable(statePath, auditPath string) error {
	st, hasState := killSwitchReadState(statePath)
	if hasState && st.Armed && len(st.PriorProfiles) == 3 {
		restore, err := killSwitchSetProfilesScript(st.PriorProfiles)
		if err == nil {
			if _, err = killSwitchScriptRun(restore); err != nil {
				appendAuditFile(auditPath, HelperAuditEntry{Actor: auditActor(auditPath), Action: "killswitch_disable", OK: false, Error: err.Error()})
				return fmt.Errorf("kill switch: restore outbound policy: %w", err)
			}
		}
	}
	if _, err := killSwitchScriptRun(killSwitchRemoveRulesScript()); err != nil {
		appendAuditFile(auditPath, HelperAuditEntry{Actor: auditActor(auditPath), Action: "killswitch_disable", OK: false, Error: err.Error()})
		return fmt.Errorf("kill switch: remove rules: %w", err)
	}
	_ = os.Remove(statePath)
	appendAuditFile(auditPath, HelperAuditEntry{Actor: auditActor(auditPath), Action: "killswitch_disable", Detail: "restored previous outbound policy", OK: true})
	return nil
}

func killSwitchQuery(statePath, auditPath string) (KillSwitchStatus, error) {
	st, _ := killSwitchReadState(statePath)
	fw, err := killSwitchQueryFirewall()
	if err != nil {
		return KillSwitchStatus{}, err
	}
	status := KillSwitchStatus{
		Armed:           st.Armed,
		EnabledAt:       st.EnabledAt,
		OutboundActions: fw.Profiles,
		RuleCount:       len(fw.Programs),
		EngineExes:      st.EngineExes,
	}
	status.ProfilesBlocked = len(fw.Profiles) == 3 && fw.Profiles[0] == 0 && fw.Profiles[1] == 0 && fw.Profiles[2] == 0
	have := map[string]bool{}
	for _, p := range fw.Programs {
		have[strings.ToLower(filepath.Clean(p))] = true
	}
	for _, exe := range st.EngineExes {
		if !have[strings.ToLower(filepath.Clean(exe))] {
			status.MissingRules = append(status.MissingRules, exe)
		}
	}
	return status, nil
}

// killSwitchSelfTest is the Test button: it checks the OS firewall really
// enforces the armed state (blocked default, every engine allowed) rather
// than trusting the in-memory toggle.
func killSwitchSelfTest(statePath, auditPath string) KillSwitchTestResult {
	res := KillSwitchTestResult{TestedAt: time.Now().UTC().Format(time.RFC3339)}
	add := func(name string, ok bool, detail string) {
		res.Checks = append(res.Checks, KillSwitchCheck{Name: name, OK: ok, Detail: detail})
		if !ok {
			res.OK = false
		}
	}
	res.OK = true
	st, hasState := killSwitchReadState(statePath)
	add("armed", hasState && st.Armed, map[bool]string{true: "kill switch state is armed", false: "kill switch is not armed"}[hasState && st.Armed])
	fw, err := killSwitchQueryFirewall()
	if err != nil {
		add("firewall_query", false, err.Error())
	} else {
		blocked := len(fw.Profiles) == 3 && fw.Profiles[0] == 0 && fw.Profiles[1] == 0 && fw.Profiles[2] == 0
		add("default_outbound_block", blocked, fmt.Sprintf("profile outbound actions: %v (0=block)", fw.Profiles))
		have := map[string]bool{}
		for _, p := range fw.Programs {
			have[strings.ToLower(filepath.Clean(p))] = true
		}
		allPresent := len(st.EngineExes) > 0
		var missing []string
		for _, exe := range st.EngineExes {
			if !have[strings.ToLower(filepath.Clean(exe))] {
				allPresent = false
				missing = append(missing, filepath.Base(exe))
			}
		}
		detail := fmt.Sprintf("%d allow rule(s) active", len(fw.Programs))
		if len(st.EngineExes) == 0 {
			detail = "no engine executable was recorded when arming"
		}
		if len(missing) > 0 {
			detail += "; missing: " + strings.Join(missing, ", ")
		}
		add("engine_allow_rules", allPresent, detail)
	}
	appendAuditFile(auditPath, HelperAuditEntry{
		Actor:  auditActor(auditPath),
		Action: "killswitch_test",
		Detail: fmt.Sprintf("ok=%v checks=%d", res.OK, len(res.Checks)),
		OK:     res.OK,
	})
	return res
}
