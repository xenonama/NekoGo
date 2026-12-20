package main

// Feature 44: audit trail of privileged helper actions. Both the elevated
// helper process and the unelevated GUI append one JSON object per line to
// <configDir>/helper-audit.jsonl; the UI reads the newest entries through
// HelperAudit().

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type HelperAuditEntry struct {
	At     string `json:"at"`
	Actor  string `json:"actor"` // gui | helper
	Action string `json:"action"`
	Detail string `json:"detail,omitempty"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

var auditWriteMu sync.Mutex

func appendAuditFile(path string, e HelperAuditEntry) {
	if path == "" {
		return
	}
	if e.At == "" {
		e.At = time.Now().UTC().Format(time.RFC3339)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	auditWriteMu.Lock()
	defer auditWriteMu.Unlock()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

func readAuditFile(path string, limit int) []HelperAuditEntry {
	if path == "" {
		return []HelperAuditEntry{}
	}
	f, err := os.Open(path)
	if err != nil {
		return []HelperAuditEntry{}
	}
	defer f.Close()
	var all []HelperAuditEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 16*1024), 512*1024)
	for sc.Scan() {
		var e HelperAuditEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Action != "" {
			all = append(all, e)
		}
	}
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	// Newest first for the audit view.
	out := make([]HelperAuditEntry, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		out = append(out, all[i])
	}
	return out
}

func (a *App) auditPath() string {
	if a != nil && a.store != nil {
		return filepath.Join(a.store.Dir(), "helper-audit.jsonl")
	}
	return ""
}

func (a *App) recordAudit(action, detail string, err error) {
	if a == nil {
		return
	}
	e := HelperAuditEntry{
		At:     time.Now().UTC().Format(time.RFC3339),
		Actor:  "gui",
		Action: strings.TrimSpace(action),
		Detail: detail,
		OK:     err == nil,
	}
	if err != nil {
		e.Error = err.Error()
	}
	appendAuditFile(a.auditPath(), e)
}

// HelperAudit returns the newest privileged-helper / kill-switch actions
// (most recent first) for the audit view.
func (a *App) HelperAudit() []HelperAuditEntry {
	return readAuditFile(a.auditPath(), 200)
}
