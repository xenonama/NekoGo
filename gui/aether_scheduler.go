package main

// aether_scheduler.go — the Aether endpoint scan scheduler (feature 15).
// Runs the normal scan path (aether.exe scan) on startup, when the
// machine's network fingerprint changes, and once a day. Every run goes
// through the same one-scan slot as a manual scan, records history, and
// never disturbs a live Aether tunnel.

import (
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	aetherSchedulerTick          = 15 * time.Second
	aetherSchedulerStartupDelay  = 4 * time.Second
	aetherSchedulerScanTimeoutMs = 120000
	aetherSchedulerDailyHour     = 3
	aetherSchedulerNow           = time.Now
	aetherSchedulerFingerprint   = localNetworkFingerprint
)

// localNetworkFingerprint hashes the up, non-loopback interface addresses
// into a stable string; a change means a network switch or new address.
func localNetworkFingerprint() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var parts []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			parts = append(parts, ifc.Name+"|"+a.String())
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

// StartAetherScheduler starts the background scheduler loop once.
func (a *App) StartAetherScheduler() {
	if a == nil || a.store == nil {
		return
	}
	a.aetherSchedMu.Lock()
	if a.aetherSchedStop != nil {
		a.aetherSchedMu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	a.aetherSchedStop = stop
	a.aetherSchedDone = done
	a.aetherSchedMu.Unlock()
	go a.aetherSchedulerLoop(stop, done)
}

// StopAetherScheduler stops the loop and waits for it to exit.
func (a *App) StopAetherScheduler() {
	if a == nil {
		return
	}
	a.aetherSchedMu.Lock()
	stop, done := a.aetherSchedStop, a.aetherSchedDone
	a.aetherSchedStop = nil
	a.aetherSchedDone = nil
	a.aetherSchedMu.Unlock()
	if stop != nil {
		close(stop)
	}
	if done != nil {
		<-done
	}
}

func (a *App) aetherSchedulerLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	delay := aetherSchedulerStartupDelay
	if delay < 0 {
		delay = 0
	}
	startTimer := time.NewTimer(delay)
	defer startTimer.Stop()
	tick := aetherSchedulerTick
	if tick <= 0 {
		tick = time.Second
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	var wg sync.WaitGroup
	defer wg.Wait()
	var lastFingerprint string

	for {
		select {
		case <-stop:
			return
		case <-startTimer.C:
			s := a.store.GetSettings()
			if s.AetherScanOnStartup {
				wg.Add(1)
				go func() {
					defer wg.Done()
					a.aetherSchedulerRun("startup", s)
				}()
			}
			// Sample the baseline only after startup so the first tick
			// does not read as a network change.
			lastFingerprint = aetherSchedulerFingerprint()
		case <-ticker.C:
			s := a.store.GetSettings()
			fp := aetherSchedulerFingerprint()
			if lastFingerprint == "" {
				lastFingerprint = fp
			} else if fp != "" && fp != lastFingerprint {
				lastFingerprint = fp
				if s.AetherScanOnNetworkChange {
					wg.Add(1)
					go func() {
						defer wg.Done()
						a.aetherSchedulerRun("network", s)
					}()
				}
			}
			if !s.AetherScanDaily {
				continue
			}
			now := aetherSchedulerNow()
			date := now.Format("2006-01-02")
			if a.aetherSchedLastDaily == date || now.Hour() < aetherSchedulerDailyHour {
				continue
			}
			a.aetherSchedLastDaily = date
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.aetherSchedulerRun("daily", s)
			}()
		}
	}
}

// aetherSchedulerRun performs one scheduled scan on the active (or first)
// Aether profile. A live tunnel or a scan already in flight is skipped
// and logged, never disturbed.
func (a *App) aetherSchedulerRun(trigger string, s Settings) {
	if a.aetherMgr == nil || a.store == nil {
		return
	}
	if a.aetherMgr.Running() {
		a.emitLog("aether-scan", "info", fmt.Sprintf("scheduled scan (%s) skipped: the Aether tunnel is connected", trigger))
		return
	}
	p, ok := a.schedulerAetherProfile()
	if !ok {
		a.emitLog("aether-scan", "info", fmt.Sprintf("scheduled scan (%s) skipped: no Aether profile", trigger))
		return
	}
	a.emitLog("aether-scan", "info", fmt.Sprintf("scheduled scan (%s) starting for %q", trigger, p.Name))
	if _, err := a.aetherScanEndpointsForProfileTrigger(p, 1, aetherSchedulerScanTimeoutMs, trigger); err != nil {
		a.emitLog("aether-scan", "warn", fmt.Sprintf("scheduled scan (%s) failed: %v", trigger, err))
	}
}

// schedulerAetherProfile returns the active profile when it is an Aether
// profile, else the first Aether profile in the store.
func (a *App) schedulerAetherProfile() (Profile, bool) {
	settings := a.store.GetSettings()
	if p, ok := a.store.GetProfile(settings.ActiveProfileID); ok && p.Protocol == "aether" {
		return p, true
	}
	for _, p := range a.store.ListProfiles() {
		if p.Protocol == "aether" {
			return p, true
		}
	}
	return Profile{}, false
}
