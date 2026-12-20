package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Feature 43: script generation, state persistence and rollback without
// touching the real Windows Firewall (killSwitchRunner seam).
func TestKillSwitchScriptsAndState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "killswitch-state.json")
	auditPath := filepath.Join(dir, "helper-audit.jsonl")

	exes := []string{`C:\Apps\NekoGo\bin\sing-box.exe`, `C:\Apps\NekoGo\bin\sing-box.exe`, `C:\Apps\NekoGo\bin\xray.exe`, "  "}
	cleaned := cleanExeList(exes)
	if len(cleaned) != 2 {
		t.Fatalf("cleanExeList = %v, want 2 unique entries", cleaned)
	}
	add := killSwitchAddRulesScript(cleaned)
	if !strings.Contains(add, "sing-box.exe") || !strings.Contains(add, "xray.exe") {
		t.Fatalf("add rules script missing engine programs: %s", add)
	}
	if !strings.Contains(add, "NekoGo Kill Switch") || !strings.Contains(add, "Direction Outbound -Action Allow") {
		t.Fatalf("add rules script shape unexpected: %s", add)
	}
	block, err := killSwitchSetProfilesScript([]int{0, 0, 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Domain", "Private", "Public"} {
		if !strings.Contains(block, p+" -DefaultOutboundAction Block") {
			t.Fatalf("block script missing %s block: %s", p, block)
		}
	}
	restore, err := killSwitchSetProfilesScript([]int{1, 0, 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(restore, "Domain -DefaultOutboundAction Allow") ||
		!strings.Contains(restore, "Public -DefaultOutboundAction Allow") {
		t.Fatalf("restore script wrong: %s", restore)
	}

	// Fake firewall: starts allowing outbound (1,1,1); records every script.
	profiles := []int{1, 1, 1}
	var scripts []string
	origRunner := killSwitchRunner
	killSwitchRunner = func(script string) (string, error) {
		scripts = append(scripts, script)
		if strings.Contains(script, "Set-NetFirewallProfile") {
			if strings.Contains(script, "Profile Domain -DefaultOutboundAction Block") {
				profiles = []int{0, 0, 0}
			} else if strings.Contains(script, "DefaultOutboundAction Allow") {
				profiles = []int{1, 1, 1}
			}
			return "", nil
		}
		if strings.Contains(script, "DefaultOutboundAction(") {
			view := killSwitchFirewallView{Profiles: profiles}
			if _, err := os.Stat(statePath); err == nil {
				if st, ok := killSwitchReadState(statePath); ok {
					view.Programs = append(view.Programs, st.EngineExes...)
				}
			}
			raw, _ := json.Marshal(view)
			return string(raw), nil
		}
		return "", nil
	}
	defer func() { killSwitchRunner = origRunner }()

	st, err := killSwitchEnable(statePath, auditPath, exes)
	if err != nil {
		t.Fatalf("killSwitchEnable: %v", err)
	}
	if !st.Armed || !st.ProfilesBlocked || len(st.MissingRules) != 0 {
		t.Fatalf("armed status = %+v", st)
	}
	persisted, ok := killSwitchReadState(statePath)
	if !ok || !persisted.Armed || len(persisted.PriorProfiles) != 3 || persisted.PriorProfiles[0] != 1 {
		t.Fatalf("persisted state = %+v, ok=%v", persisted, ok)
	}
	// Add rules must run before the block policy is applied.
	addIdx, blockIdx := -1, -1
	for i, s := range scripts {
		if strings.Contains(s, "New-NetFirewallRule") && addIdx < 0 {
			addIdx = i
		}
		if strings.Contains(s, "Set-NetFirewallProfile") && strings.Contains(s, "Block") && blockIdx < 0 {
			blockIdx = i
		}
	}
	if addIdx < 0 || blockIdx < 0 || addIdx > blockIdx {
		t.Fatalf("expected allow rules before block policy, add=%d block=%d scripts=%d", addIdx, blockIdx, len(scripts))
	}

	// Self-test passes against the armed fake firewall.
	res := killSwitchSelfTest(statePath, auditPath)
	if !res.OK {
		t.Fatalf("self-test failed: %+v", res)
	}

	// Re-arming after an engine crash keeps the original prior policy.
	scripts = nil
	if _, err := killSwitchEnable(statePath, auditPath, cleaned); err != nil {
		t.Fatalf("re-arm: %v", err)
	}
	again, _ := killSwitchReadState(statePath)
	if again.PriorProfiles[0] != 1 {
		t.Fatalf("prior policy overwritten on re-arm: %+v", again.PriorProfiles)
	}

	// Disabling restores the previous outbound policy and removes rules.
	if err := killSwitchDisable(statePath, auditPath); err != nil {
		t.Fatalf("killSwitchDisable: %v", err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("state file should be removed after disable: %v", err)
	}
	if profiles[0] != 1 || profiles[1] != 1 || profiles[2] != 1 {
		t.Fatalf("prior outbound policy not restored: %v", profiles)
	}
	last := scripts[len(scripts)-1]
	if !strings.Contains(last, "Remove-NetFirewallRule") {
		t.Fatalf("last script should remove rules, got: %s", last)
	}

	// Audit trail is newest-first and has entries for enable/disable/test.
	entries := readAuditFile(auditPath, 50)
	if len(entries) < 3 {
		t.Fatalf("expected audit entries, got %d", len(entries))
	}
	if entries[0].Action != "killswitch_disable" {
		t.Fatalf("newest audit entry = %q", entries[0].Action)
	}
}

func TestKillSwitchEnableRollsBackOnPolicyFailure(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "killswitch-state.json")
	auditPath := filepath.Join(dir, "helper-audit.jsonl")
	origRunner := killSwitchRunner
	var restoreRan bool
	killSwitchRunner = func(script string) (string, error) {
		switch {
		case strings.Contains(script, "DefaultOutboundAction("):
			return `{"profiles":[1,1,1],"programs":[]}`, nil
		case strings.Contains(script, "New-NetFirewallRule"):
			return "", nil
		case strings.Contains(script, "Set-NetFirewallProfile") && strings.Contains(script, "Block"):
			return "", os.ErrPermission
		case strings.Contains(script, "Set-NetFirewallProfile") && strings.Contains(script, "Allow"):
			restoreRan = true
			return "", nil
		}
		return "", nil
	}
	defer func() { killSwitchRunner = origRunner }()

	if _, err := killSwitchEnable(statePath, auditPath, []string{`C:\x\sing-box.exe`}); err == nil {
		t.Fatal("expected failure when block policy fails")
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("state file should be rolled back: %v", err)
	}
	if !restoreRan {
		t.Fatal("prior policy restore script was not run on rollback")
	}
}

// Feature 46: MemoryStats reports a working set, trims on demand, and the
// minimized timer releases buffers only while still hidden.
func TestMemoryTrimStats(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, nil)
	before := app.MemoryStats()
	if before.WorkingSetBytes == 0 {
		t.Skip("process working set unavailable on this platform")
	}
	app.logMu.Lock()
	for i := 0; i < 2000; i++ {
		app.logBuf = append(app.logBuf, LogEntry{ID: uint64(i + 1), Level: "info", Source: "test", Message: "line"})
	}
	app.logMu.Unlock()

	trimmed := app.trimMemoryNow(false)
	if trimmed.TrimCount != 1 || trimmed.TrimmedAt == "" {
		t.Fatalf("trim stats not recorded: %+v", trimmed)
	}
	if trimmed.BeforeBytes == 0 || trimmed.AfterBytes == 0 {
		t.Fatalf("before/after working set missing: %+v", trimmed)
	}
	if got := len(app.LogHistory()); got > trimmedLogBufferCap {
		t.Fatalf("log buffer not capped after trim: %d", got)
	}

	// Minimize schedules a delayed trim using the configured minutes.
	origDelay := memoryTrimDelay
	memoryTrimDelay = func(int) time.Duration { return 15 * time.Millisecond }
	defer func() { memoryTrimDelay = origDelay }()
	settings := store.GetSettings()
	settings.MemoryTrimMinutes = 1
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	app.NoteWindowMinimized(true)
	if st := app.MemoryStats(); !st.Minimized || !st.TrimScheduled {
		t.Fatalf("minimized state not observed: %+v", st)
	}
	deadline := time.Now().Add(2 * time.Second)
	for app.MemoryStats().TrimCount < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := app.MemoryStats(); st.TrimCount < 2 || st.TrimScheduled {
		t.Fatalf("scheduled trim did not run/clear while minimized: %+v", st)
	}
	app.NoteWindowMinimized(false)
	if st := app.MemoryStats(); st.Minimized || st.TrimScheduled {
		t.Fatalf("restore did not cancel scheduled trim: %+v", st)
	}
}

// Feature 48: staged connect timings are recorded newest-first with overlap.
func TestConnectTraceStages(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, nil)
	if app.ConnectStages() != nil {
		t.Fatal("expected nil trace before first connect")
	}
	b := app.beginConnectTrace("profile-1")
	prep := time.Now()
	time.Sleep(5 * time.Millisecond)
	b.add("prepare", prep, false)
	wait := time.Now()
	time.Sleep(5 * time.Millisecond)
	b.add("orphan_scan_wait", wait, true)
	b.finish(app, nil)
	tr := app.ConnectStages()
	if tr == nil || tr.ProfileID != "profile-1" || !tr.Success || len(tr.Stages) != 2 {
		t.Fatalf("trace = %+v", tr)
	}
	if tr.Stages[0].Name != "prepare" || tr.Stages[0].DurationMs <= 0 {
		t.Fatalf("prepare stage = %+v", tr.Stages[0])
	}
	if tr.Stages[1].Name != "orphan_scan_wait" || !tr.Stages[1].Overlapped || tr.Overlapped <= 0 {
		t.Fatalf("overlap not recorded: %+v total=%d", tr.Stages[1], tr.Overlapped)
	}
	// Returned copy must not alias the stored trace.
	tr.Stages[0].Name = "mutated"
	if app.ConnectStages().Stages[0].Name != "prepare" {
		t.Fatal("ConnectStages returned aliased slice")
	}
}

// Feature 49: control token is generated once, persisted with 0600, and
// helper audit entries append/read newest-first.
func TestControlTokenAndAuditTrail(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "control-token")
	tok1, err := loadOrCreateControlToken(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok1) < 32 {
		t.Fatalf("token too short: %d", len(tok1))
	}
	tok2, err := loadOrCreateControlToken(tokenPath)
	if err != nil || tok2 != tok1 {
		t.Fatalf("token not reused: %q vs %q (%v)", tok1, tok2, err)
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Fatal("token file empty")
	}

	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, nil)
	app.recordAudit("helper_start", "connected", nil)
	app.recordAudit("killswitch_toggle", "enabled=true", os.ErrPermission)
	entries := app.HelperAudit()
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(entries))
	}
	if entries[0].Action != "killswitch_toggle" || entries[0].OK || entries[0].Error == "" {
		t.Fatalf("newest audit entry = %+v", entries[0])
	}
	if entries[1].Action != "helper_start" || !entries[1].OK {
		t.Fatalf("oldest audit entry = %+v", entries[1])
	}
}

// Feature 47 backend support: LogHistory returns a detached copy so trimming
// can never mutate a slice the UI/binding is iterating.
func TestLogHistoryCopy(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(store, nil)
	app.logMu.Lock()
	app.logBuf = []LogEntry{{ID: 1, Message: "a"}, {ID: 2, Message: "b"}}
	app.logMu.Unlock()
	hist := app.LogHistory()
	if len(hist) != 2 {
		t.Fatalf("history len = %d", len(hist))
	}
	hist[0].Message = "changed"
	if app.LogHistory()[0].Message != "a" {
		t.Fatal("LogHistory returned aliased entries")
	}
}
