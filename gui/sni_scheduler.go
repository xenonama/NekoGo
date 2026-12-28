package main

// sni_scheduler.go ? the SNI auto-scan scheduler, the SNI tab's
// counterpart of aether_scheduler.go. Runs the checked IP x decoy-SNI
// auto scan on startup, when the machine's network fingerprint changes,
// and once a day. Every run goes through the same single scanner slot
// as a manual scan or connect-time scan, stamps the checked rows, pins
// the fastest passing pair, records SNIAutoScanHistory and logs to the
// "spoof" source the SNI tab shows. For configured lists nothing is ever
// added or removed; when Auto-Scan is on and both lists are empty the
// scanner instead runs the complete pre-built list flow and appends the
// passing entries marked AutoAdded. When no pair passes the previous
// selection stays in force.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	sniSchedulerTick         = 15 * time.Second
	sniSchedulerStartupDelay = 4 * time.Second
	sniSchedulerDailyHour    = 3
	sniSchedulerNow          = time.Now
	sniSchedulerFingerprint  = localNetworkFingerprint
)

// StartSNIScheduler starts the background scheduler loop once.
func (a *App) StartSNIScheduler() {
	if a == nil || a.store == nil {
		return
	}
	a.sniSchedMu.Lock()
	if a.sniSchedStop != nil {
		a.sniSchedMu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	a.sniSchedStop = stop
	a.sniSchedDone = done
	a.sniSchedMu.Unlock()
	go a.sniSchedulerLoop(stop, done)
}

// StopSNIScheduler stops the loop and waits for it to exit.
func (a *App) StopSNIScheduler() {
	if a == nil {
		return
	}
	a.sniSchedMu.Lock()
	stop, done := a.sniSchedStop, a.sniSchedDone
	a.sniSchedStop = nil
	a.sniSchedDone = nil
	a.sniSchedMu.Unlock()
	if stop != nil {
		close(stop)
	}
	if done != nil {
		<-done
	}
}

func (a *App) sniSchedulerLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	delay := sniSchedulerStartupDelay
	if delay < 0 {
		delay = 0
	}
	startTimer := time.NewTimer(delay)
	defer startTimer.Stop()
	tick := sniSchedulerTick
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
			if s.SNIAutoScanOnStartup {
				wg.Add(1)
				go func() {
					defer wg.Done()
					a.sniSchedulerRun("startup", s)
				}()
			}
			// Sample the baseline only after startup so the first tick
			// does not read as a network change.
			lastFingerprint = sniSchedulerFingerprint()
		case <-ticker.C:
			s := a.store.GetSettings()
			fp := sniSchedulerFingerprint()
			if lastFingerprint == "" {
				lastFingerprint = fp
			} else if fp != "" && fp != lastFingerprint {
				lastFingerprint = fp
				if s.SNIAutoScanOnNetworkChange {
					wg.Add(1)
					go func() {
						defer wg.Done()
						a.sniSchedulerRun("network", s)
					}()
				}
			}
			if !s.SNIAutoScanDaily {
				continue
			}
			now := sniSchedulerNow()
			date := now.Format("2006-01-02")
			if a.sniSchedLastDaily == date || now.Hour() < sniSchedulerDailyHour {
				continue
			}
			a.sniSchedLastDaily = date
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.sniSchedulerRun("daily", s)
			}()
		}
	}
}

// schedulerSNIProfile returns the active profile when it is a spoof-core
// profile, else the first spoof-core profile in the store. The profile is
// only a fallback source for a missing checked dimension; the checked
// lists are the scan's primary candidates.
func (a *App) schedulerSNIProfile(settings Settings) (Profile, bool) {
	if p, ok := a.store.GetProfile(settings.ActiveProfileID); ok && p.Core.IsSpoof() {
		return p, true
	}
	for _, p := range a.store.ListProfiles() {
		if p.Core.IsSpoof() {
			return p, true
		}
	}
	return Profile{}, false
}

// sniSchedulerRun performs one scheduled checked-list scan. A scan
// already holding the shared slot is skipped and logged, never queued
// on top of the running one.
func (a *App) sniSchedulerRun(trigger string, _ Settings) {
	if a == nil || a.store == nil {
		return
	}
	s := a.store.GetSettings()
	emit := func(level, msg string) { a.emitLog("spoof", level, msg) }
	if !spoofEnabled(s) {
		emit("info", fmt.Sprintf("scheduled SNI scan (%s) skipped: SNI spoofing engine is disabled", trigger))
		return
	}
	// Mirror the Aether scheduler: a live spoof tunnel is never disturbed
	// by a background scan pinning a different pair underneath it.
	if a.spoofMgr != nil && a.spoofMgr.IsRunning() {
		emit("info", fmt.Sprintf("scheduled SNI scan (%s) skipped: the SNI-spoof tunnel is connected", trigger))
		return
	}
	if sniAutoScanPrebuiltPending(s) {
		a.sniSchedulerRunPrebuilt(trigger, emit)
		return
	}
	var prof *Profile
	if p, ok := a.schedulerSNIProfile(s); ok {
		prof = &p
	}
	ips, snis, candErr := autoScanSNICandidates(prof, s)
	if len(ips) == 0 || len(snis) == 0 {
		msg := fmt.Sprintf("scheduled SNI scan (%s) skipped: no checked IP/SNI candidates", trigger)
		if candErr != nil {
			msg += fmt.Sprintf(" (%v)", candErr)
		}
		emit("info", msg)
		return
	}
	emit("info", fmt.Sprintf("scheduled SNI scan (%s) probing %d IP(s) x %d SNI(s) (%d pairs)",
		trigger, len(ips), len(snis), len(ips)*len(snis)))

	stageCtx, cancel := context.WithTimeout(context.Background(), sniAutoScanBudget)
	defer cancel()
	results, scanErr := a.runSNIAutoScanProbesSkipMode(stageCtx, ips, snis, "", "", sniAutoScanPickFirst(s))
	if errors.Is(scanErr, errSNIAutoScanBusy) {
		emit("warn", fmt.Sprintf("scheduled SNI scan (%s) skipped: a scan is already running", trigger))
		return
	}
	if errors.Is(scanErr, context.Canceled) {
		emit("info", fmt.Sprintf("scheduled SNI scan (%s) cancelled; keeping the current selection", trigger))
		a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, len(results), countAutoScanPassed(results), "cancelled")
		return
	}
	best, hasBest := pickBestAutoScanPair(results)
	timedOut := errors.Is(scanErr, context.DeadlineExceeded)
	if !hasBest {
		fb := a.autoScanFallbackPools(context.Background(), s, ips, snis, results, sniAutoScanPickFirst(s), emit, nil)
		if fb.Busy {
			emit("warn", fmt.Sprintf("scheduled SNI scan (%s) skipped: a scan is already running", trigger))
			return
		}
		if fb.Cancelled {
			emit("info", fmt.Sprintf("scheduled SNI scan (%s) cancelled; keeping the current selection", trigger))
			a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, len(results)+len(fb.Results),
				countAutoScanPassed(results)+countAutoScanPassed(fb.Results), "cancelled")
			return
		}
		if fb.TimedOut {
			timedOut = true
		}
		results = append(results, fb.Results...)
		best, hasBest = pickBestAutoScanPair(results)
	}
	applied, err := a.persistAutoScanResults(results, best, hasBest)
	if err != nil {
		emit("error", fmt.Sprintf("scheduled SNI scan (%s): save results failed: %v", trigger, err))
		a.recordSNIAutoScanHistory(trigger, best, false, len(results), countAutoScanPassed(results), fmt.Sprintf("save results failed: %v", err))
		return
	}
	okCount := countAutoScanPassed(results)
	if !hasBest {
		if timedOut {
			emit("warn", fmt.Sprintf("scheduled SNI scan (%s) timed out after %d probe(s); no working pair, keeping the current selection", trigger, len(results)))
			a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, len(results), okCount, "timed out; no working pair")
		} else {
			emit("warn", fmt.Sprintf("scheduled SNI scan (%s): %d pair(s) probed, none passed; keeping the current selection", trigger, len(results)))
			a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, len(results), okCount, "no passing pair")
		}
		return
	}
	if applied {
		emit("info", fmt.Sprintf("scheduled SNI scan (%s) selected %s / %s (%d ms; %d/%d probes passed)",
			trigger, best.Result.IP, best.Result.SNI, best.Result.LatencyMs, okCount, len(results)))
		a.recordSNIAutoScanHistory(trigger, best, true, len(results), okCount, "")
	} else {
		emit("warn", fmt.Sprintf("scheduled SNI scan (%s) best %s / %s changed during the scan; keeping the current selection",
			trigger, best.Result.IP, best.Result.SNI))
		a.recordSNIAutoScanHistory(trigger, best, false, len(results), okCount, "selection changed during scan")
	}
}
