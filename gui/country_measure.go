package main

// country_measure.go — automatic real-egress country measurement for
// opaque profile kinds (Aether tunnels and SNI-spoofing relays).
//
// Their dialled endpoint often belongs to a Cloudflare anycast front whose
// GeoIP country (typically US) is unrelated to where traffic actually
// exits. Endpoint lookup is therefore skipped for them (see
// profileCountryNeedsMeasurement) and their flag is stamped only from a
// measured egress.
//
// This worker fills those flags in the background, one profile at a time:
// throwing a full Aether / SNI-spoof / per-profile engine up concurrently
// would fight over the shared WARP identity files and the WinDivert front,
// so a single sequential pass is used. The active profile (when it is one
// of the opaque kinds and currently running) is measured through its live
// local proxy instead of a throwaway core. Successful measurements are
// force-stamped even when GeoIPAutoDetect is off, because a measured exit
// country is the profile's real flag, not an optional endpoint convenience.

import (
	"fmt"
	"time"
)

var (
	// countryMeasureStartupDelay lets the window and first Connect settle
	// before the sequential probe pass begins.
	countryMeasureStartupDelay = 2 * time.Second
	// countryMeasureRetryAfter throttles retries of profiles whose last
	// measurement attempt failed (persisted as CountryProbeAt in state.json).
	countryMeasureRetryAfter = 6 * time.Hour
	// countryMeasureBusyRetry is how soon to retry profiles that were
	// skipped because a live Aether tunnel holds the shared WARP identity.
	countryMeasureBusyRetry = 30 * time.Second
	// countryMeasureTimeoutMs bounds one throwaway-core egress probe.
	countryMeasureTimeoutMs = 15000
)

// opaqueEgressProbe measures a profile's egress through a throwaway core.
// A variable so tests can inject a measurement without spawning engines.
var opaqueEgressProbe = func(a *App, p *Profile, settings Settings) (*IPTestResult, error) {
	if a == nil || a.cores == nil {
		return nil, fmt.Errorf("core manager unavailable")
	}
	return a.cores.EphemeralIPTest(p, settings, countryMeasureTimeoutMs, probeOwnerCountry)
}

// StartCountryMeasurementWorker starts the sequential background worker
// once. It immediately queues a pass over every opaque profile still
// missing its measured flag.
func (a *App) StartCountryMeasurementWorker() {
	if a == nil || a.store == nil {
		return
	}
	a.countryMeasureMu.Lock()
	if a.countryMeasureStop != nil {
		a.countryMeasureMu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	a.countryMeasureStop = stop
	a.countryMeasureDone = done
	a.countryMeasureWake = wake
	a.countryMeasureForce = false
	a.countryMeasureAll = true
	a.countryMeasureTargets = nil
	a.countryMeasureMu.Unlock()
	go a.countryMeasureLoop(stop, done, wake)
}

// StopCountryMeasurementWorker aborts an in-flight throwaway probe and
// waits for the worker loop to exit, so no runtime-state write outlives
// Shutdown or a test's TempDir.
func (a *App) StopCountryMeasurementWorker() {
	if a == nil {
		return
	}
	a.countryMeasureMu.Lock()
	if a.countryMeasureStop == nil {
		a.countryMeasureMu.Unlock()
		return
	}
	stop, done := a.countryMeasureStop, a.countryMeasureDone
	a.countryMeasureStop = nil
	a.countryMeasureDone = nil
	a.countryMeasureWake = nil
	a.countryMeasureForce = false
	a.countryMeasureAll = false
	a.countryMeasureTargets = nil
	a.countryMeasureMu.Unlock()
	close(stop)
	if a.cores != nil {
		a.cores.StopEphemeralTests(probeOwnerCountry)
	}
	<-done
}

// kickCountryMeasurementProfile queues one profile for measurement. force
// ignores an existing flag and the failure-retry cooldown (explicit
// re-detect). A nil worker (tests / before startup) makes this a no-op.
func (a *App) kickCountryMeasurementProfile(id string, force bool) {
	if a == nil || id == "" {
		return
	}
	a.countryMeasureMu.Lock()
	wake := a.countryMeasureWake
	if wake == nil {
		a.countryMeasureMu.Unlock()
		return
	}
	if force {
		a.countryMeasureForce = true
	}
	if !a.countryMeasureAll {
		if a.countryMeasureTargets == nil {
			a.countryMeasureTargets = make(map[string]bool)
		}
		a.countryMeasureTargets[id] = true
	}
	a.countryMeasureMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// kickCountryMeasurementAll queues a pass over all opaque profiles. force
// re-measures profiles that already have a flag (manual refresh).
func (a *App) kickCountryMeasurementAll(force bool) {
	if a == nil {
		return
	}
	a.countryMeasureMu.Lock()
	wake := a.countryMeasureWake
	if wake == nil {
		a.countryMeasureMu.Unlock()
		return
	}
	a.countryMeasureAll = true
	a.countryMeasureTargets = nil
	if force {
		a.countryMeasureForce = true
	}
	a.countryMeasureMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (a *App) takeCountryMeasureRequest() (force, all bool, targets map[string]bool) {
	a.countryMeasureMu.Lock()
	defer a.countryMeasureMu.Unlock()
	force, all, targets = a.countryMeasureForce, a.countryMeasureAll, a.countryMeasureTargets
	a.countryMeasureForce = false
	a.countryMeasureAll = false
	a.countryMeasureTargets = nil
	return force, all, targets
}

func (a *App) countryMeasureLoop(stop <-chan struct{}, done chan<- struct{}, wake <-chan struct{}) {
	defer close(done)
	if delay := countryMeasureStartupDelay; delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
		case <-wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
	}
	retry := false
	for {
		if a.isQuitting() {
			return
		}
		force, all, targets := a.takeCountryMeasureRequest()
		if !all && len(targets) == 0 {
			if !retry {
				select {
				case <-stop:
					return
				case <-wake:
					continue
				}
			}
			// The retry timer fired: run another pass so throttled or
			// busy profiles get another chance without an external kick.
			all = true
		}
		retry = false
		res := a.measureOpaqueCountries(stop, "background", force, all, targets)
		if a.isQuitting() || countryMeasureStopped(stop) {
			return
		}
		wait := res.nextWait
		if res.busy > 0 && (wait <= 0 || countryMeasureBusyRetry < wait) {
			wait = countryMeasureBusyRetry
		}
		if wait <= 0 {
			select {
			case <-stop:
				return
			case <-wake:
				continue
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
			retry = true
			continue
		case <-wake:
			timer.Stop()
			continue
		}
	}
}

type countryMeasureResult struct {
	attempted int
	updated   int
	busy      int
	failed    int
	marked    int
	nextWait  time.Duration
}

func countryMeasureStopped(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

func countryProbeFresh(p *Profile, now time.Time) bool {
	if p == nil || p.CountryProbeAt == nil {
		return false
	}
	return now.Sub(*p.CountryProbeAt) < countryMeasureRetryAfter
}

func minCountryMeasureWait(cur, next time.Duration) time.Duration {
	if next <= 0 {
		return cur
	}
	if cur <= 0 || next < cur {
		return next
	}
	return cur
}

// recordCountryProbeAttempt stamps the last egress-measurement attempt
// timestamp (runtime state only).
func (a *App) recordCountryProbeAttempt(id string, at time.Time) {
	if a == nil || a.store == nil || id == "" {
		return
	}
	a.store.UpdateProfileCountryProbeAt(id, &at)
}

// measureOpaqueCountries runs one sequential pass over the requested opaque
// profiles. It is deliberately single-threaded: throwaway Aether probes
// share WARP identity files and throwaway spoof probes share the WinDivert
// front. Active profiles are measured through the live proxy and ordered
// first so the currently-used config gets its flag immediately.
func (a *App) measureOpaqueCountries(stop <-chan struct{}, trigger string, force, all bool, targets map[string]bool) countryMeasureResult {
	var res countryMeasureResult
	if a == nil || a.store == nil {
		return res
	}
	profiles := a.store.ListProfiles()
	now := time.Now()
	queue := make([]Profile, 0, len(profiles))
	for _, p := range profiles {
		if countryMeasureStopped(stop) || a.isQuitting() {
			return res
		}
		if !all && !targets[p.ID] {
			continue
		}
		if !profileCountryNeedsMeasurement(&p) {
			continue
		}
		if !force {
			if p.CountryCode != "" {
				continue
			}
			if p.CountryProbeAt != nil {
				remaining := countryMeasureRetryAfter - now.Sub(*p.CountryProbeAt)
				if remaining > 0 {
					res.nextWait = minCountryMeasureWait(res.nextWait, remaining)
					continue
				}
			}
		}
		queue = append(queue, p)
	}
	// Put the active running profile first, when it is in this pass.
	if a.cores != nil {
		if _, activeID, running := a.cores.Status(); running && activeID != "" {
			for i := range queue {
				if queue[i].ID != activeID {
					continue
				}
				if i > 0 {
					active := queue[i]
					copy(queue[1:i+1], queue[:i])
					queue[0] = active
				}
				break
			}
		}
	}
	for _, snap := range queue {
		if countryMeasureStopped(stop) || a.isQuitting() {
			break
		}
		p, ok := a.store.GetProfile(snap.ID)
		if !ok || !profileCountryNeedsMeasurement(&p) {
			continue
		}
		if !force {
			if p.CountryCode != "" || countryProbeFresh(&p, time.Now()) {
				continue
			}
		}
		settings := a.store.GetSettings()
		liveRunning, activeID := false, ""
		if a.cores != nil {
			_, activeID, liveRunning = a.cores.Status()
		}
		isActive := liveRunning && activeID == p.ID
		if !isActive && liveRunning {
			// Never spawn a throwaway spoof/Aether engine while a live
			// connection is up: the engine would share the WinDivert front
			// or the WARP identity files with the connection and reset its
			// traffic. Leave the profile eligible (no cooldown marker); the
			// loop retries after the disconnect kick or busyRetry timer.
			res.busy++
			continue
		}
		if !isActive && spoofConnectEnabled(&p, settings) && guiUnelevated() {
			// WinDivert needs an elevated process. A throwaway spoof engine
			// started unelevated exits at once; don't burn the long failure
			// cooldown on that — retry later (startup auto-elevation or the
			// RelaunchAsAdmin handoff usually fixes it first).
			res.busy++
			continue
		}
		res.attempted++
		var r *IPTestResult
		var err error
		if isActive {
			// The live proxy already carries this profile's traffic; never
			// start a throwaway engine that would fight the active tunnel.
			r = egressCountryProbe(a)
			if r != nil {
				// The connection can switch or drop while the probe runs;
				// its egress then belongs to another profile, not p.
				if _, curID, still := a.cores.Status(); !still || curID != p.ID {
					res.busy++
					continue
				}
			}
		} else {
			r, err = opaqueEgressProbe(a, &p, settings)
		}
		if countryMeasureStopped(stop) || a.isQuitting() {
			break
		}
		if err != nil {
			if isProbeBusyError(err) {
				// A live connection holds the WinDivert front or WARP
				// identity, or a live Start preempted the probe; retry
				// later without consuming the failure cooldown.
				res.busy++
				continue
			}
			res.failed++
			a.recordCountryProbeAttempt(p.ID, time.Now())
			res.marked++
			if p.CountryCode == "" {
				res.nextWait = minCountryMeasureWait(res.nextWait, countryMeasureRetryAfter)
			}
			continue
		}
		if r == nil {
			if isActive {
				// The live proxy can be briefly busy/unready; don't consume
				// the long failure cooldown for it.
				res.busy++
				continue
			}
			res.failed++
			a.recordCountryProbeAttempt(p.ID, time.Now())
			res.marked++
			if p.CountryCode == "" {
				res.nextWait = minCountryMeasureWait(res.nextWait, countryMeasureRetryAfter)
			}
			continue
		}
		a.fillCountryName(r)
		changed := a.stampMeasuredCountry(p.ID, r, true)
		cur, ok := a.store.GetProfile(p.ID)
		if ok && cur.CountryCode != "" {
			a.recordCountryProbeAttempt(p.ID, time.Now())
			res.marked++
			if changed {
				res.updated++
				a.emitLog("gui", "info", fmt.Sprintf("GeoIP: measured egress for %q -> %s (%s)",
					p.Name, cur.CountryCode, cur.CountryName))
			}
			continue
		}
		if isActive {
			res.busy++
			continue
		}
		res.failed++
		a.recordCountryProbeAttempt(p.ID, time.Now())
		res.marked++
		if p.CountryCode == "" {
			res.nextWait = minCountryMeasureWait(res.nextWait, countryMeasureRetryAfter)
		}
	}
	if res.marked > 0 {
		if err := a.store.Flush(); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("GeoIP: saving egress probe state failed: %v", err))
		}
	}
	if res.attempted > 0 && (res.updated > 0 || res.busy > 0 || res.failed > 0) {
		a.emitLog("gui", "info", fmt.Sprintf("GeoIP egress pass (%s): %d measured, %d updated, %d busy, %d failed",
			trigger, res.attempted, res.updated, res.busy, res.failed))
	}
	return res
}
