package main

import (
	"net/url"
	"strings"
	"time"
)

// ConfigRepairReport describes what RepairConfig changed. Empty lists and
// zero counts mean that part was already clean.
type ConfigRepairReport struct {
	RemovedProfiles      []string `json:"removedProfiles,omitempty"`
	PrunedStateEntries   int      `json:"prunedStateEntries,omitempty"`
	ClearedActiveProfile string   `json:"clearedActiveProfile,omitempty"`
	RemovedProxyGroups   []string `json:"removedProxyGroups,omitempty"`
	RemovedSubscriptions []string `json:"removedSubscriptions,omitempty"`
	RemovedCollapsed     int      `json:"removedCollapsedGroups,omitempty"`
	Changed              bool     `json:"changed"`
}

// Repair config normalises the parts of the store that can drift:
// duplicate profiles left by overlapping imports, runtime-state entries
// whose profile no longer exists, an active-profile id that points at a
// deleted row, duplicate/empty proxy groups, and subscription records
// whose URL cannot be fetched at all.
//
// protectedID wins over its duplicate twin: repairing while a profile is
// connected must never delete the running one. The repair is one atomic
// config write, then a state.json rewrite from the surviving profiles, so
// the next launch starts from the same shape.
func (c *ConfigStore) Repair(protectedID string) (ConfigRepairReport, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var report ConfigRepairReport
	previousProfiles := c.profiles
	previousSettings := c.settings

	// Count the stale sidecar rows before rebuilding; the write below
	// removes all of them (the state is derived from live profiles).
	if state, exists, err := readConfigState(c.statePath); err == nil && exists {
		liveProfiles := make(map[string]bool, len(c.profiles))
		for _, p := range c.profiles {
			liveProfiles[p.ID] = true
		}
		for id := range state.Profiles {
			if !liveProfiles[id] {
				report.PrunedStateEntries++
			}
		}
		liveIPs := make(map[string]bool, len(c.settings.SNIIPs))
		for _, e := range c.settings.SNIIPs {
			liveIPs[e.IP] = true
		}
		for ip := range state.SNIIPs {
			if !liveIPs[ip] {
				report.PrunedStateEntries++
			}
		}
		liveSNIs := make(map[string]bool, len(c.settings.SNISNIs))
		for _, e := range c.settings.SNISNIs {
			liveSNIs[e.Host] = true
		}
		for host := range state.SNISNIs {
			if !liveSNIs[host] {
				report.PrunedStateEntries++
			}
		}
	}

	// Duplicate profiles: identical endpoint, credentials and transport.
	// The first row wins unless the protected (connected) row is a later
	// duplicate.
	kept := make([]Profile, 0, len(c.profiles))
	index := make(map[string]int, len(c.profiles))
	for _, p := range c.profiles {
		key := dedupeKey(&p)
		if at, ok := index[key]; ok {
			if p.ID == protectedID && kept[at].ID != protectedID {
				report.RemovedProfiles = append(report.RemovedProfiles, kept[at].Name)
				kept[at] = p
			} else {
				report.RemovedProfiles = append(report.RemovedProfiles, p.Name)
			}
			continue
		}
		index[key] = len(kept)
		kept = append(kept, p)
	}
	c.profiles = kept

	liveIDs := make(map[string]bool, len(c.profiles))
	for _, p := range c.profiles {
		liveIDs[p.ID] = true
	}
	if c.settings.ActiveProfileID != "" && !liveIDs[c.settings.ActiveProfileID] {
		report.ClearedActiveProfile = c.settings.ActiveProfileID
		c.settings.ActiveProfileID = ""
	}

	// Proxy groups: drop empty names and exact duplicates, keeping the
	// first occurrence so the user's order survives.
	c.settings.ProxyGroups, report.RemovedProxyGroups = cleanGroupList(c.settings.ProxyGroups)
	groupSet := make(map[string]bool, len(c.settings.ProxyGroups))
	for _, g := range c.settings.ProxyGroups {
		groupSet[g] = true
	}
	for _, p := range c.profiles {
		if p.Group != "" {
			groupSet[p.Group] = true
		}
	}
	if len(c.settings.CollapsedProxyGroups) > 0 {
		cleaned := make([]string, 0, len(c.settings.CollapsedProxyGroups))
		seen := make(map[string]bool, len(c.settings.CollapsedProxyGroups))
		for _, g := range c.settings.CollapsedProxyGroups {
			if g == "" || seen[g] || !groupSet[g] {
				report.RemovedCollapsed++
				continue
			}
			seen[g] = true
			cleaned = append(cleaned, g)
		}
		c.settings.CollapsedProxyGroups = cleaned
	}

	// Subscription records whose URL can never be fetched. This is a
	// shape check only: a reachable check would make Repair slow and
	// fail on an offline machine, which is exactly when users need it.
	if len(c.settings.Subscriptions) > 0 {
		valid := make([]Subscription, 0, len(c.settings.Subscriptions))
		for _, s := range c.settings.Subscriptions {
			if !repairableSubscriptionURL(s.URL) {
				label := strings.TrimSpace(s.Name)
				if label == "" {
					label = strings.TrimSpace(s.URL)
				}
				report.RemovedSubscriptions = append(report.RemovedSubscriptions, label)
				continue
			}
			valid = append(valid, s)
		}
		c.settings.Subscriptions = valid
	}

	report.Changed = len(report.RemovedProfiles) > 0 ||
		report.PrunedStateEntries > 0 ||
		report.ClearedActiveProfile != "" ||
		len(report.RemovedProxyGroups) > 0 ||
		len(report.RemovedSubscriptions) > 0 ||
		report.RemovedCollapsed > 0

	if report.Changed {
		if err := c.saveLocked(); err != nil {
			c.profiles = previousProfiles
			c.settings = previousSettings
			return report, err
		}
	}

	// Rewrite the sidecar from the surviving rows. This is the actual
	// prune: state.json used to keep ids of deleted profiles until the
	// next unrelated state change happened to flush it.
	if err := c.writeStateValueLocked(c.currentRuntimeStateLocked()); err != nil {
		return report, err
	}
	if c.stateTimer != nil {
		c.stateTimer.Stop()
		c.stateTimer = nil
	}
	c.statePresent = true
	c.stateDirty = false
	c.stateMigrationPending = false
	c.migrationState = configState{}
	c.stateFirstDirty = time.Time{}
	c.stateNext = time.Time{}
	c.stateRetry = 0
	c.stateFailureLogged = false
	return report, nil
}

// cleanGroupList drops empty/duplicate names and returns them for the
// repair report.
func cleanGroupList(in []string) ([]string, []string) {
	if len(in) == 0 {
		return in, nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	var removed []string
	for _, g := range in {
		g = strings.TrimSpace(g)
		if g == "" || seen[g] {
			removed = append(removed, g)
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	return out, removed
}

// repairableSubscriptionURL rejects only shapes the fetcher cannot use.
// The first URL is the user's choice, so LAN hosts and unusual ports are
// deliberately allowed; the scheme and host are what must exist.
func repairableSubscriptionURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// RepairConfig is the bound action behind the Settings repair card.
func (a *App) RepairConfig() (ConfigRepairReport, error) {
	// Never let the repair delete the profile that is carrying traffic.
	_, runningID, running := a.cores.Status()
	protected := runningID
	if !running {
		protected = a.store.GetSettings().ActiveProfileID
	}
	report, err := a.store.Repair(protected)
	if err != nil {
		a.emitLog("gui", "error", "Repair config failed: "+err.Error())
		return report, err
	}
	if report.Changed {
		a.emitLog("gui", "info", "Repair config: profile/state/settings cleanup applied")
	}
	return report, nil
}
