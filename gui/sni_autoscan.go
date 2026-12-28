package main

// sni_autoscan.go — opt-in SNI auto scanner.
//
// When Settings.SNIAutoScanOnConnect is enabled, a CoreSpoof connect
// (while the spoof engine is enabled) first pings the checked entries the
// user configured: every checked IP against the selected/fallback SNI,
// every checked SNI against the selected/fallback IP, or both when both
// lists have checked entries. If all of those pings pass, the connect
// goes ahead with no further probing. If any ping fails (or the check is
// incomplete), the scanner looks for more SNIs and IPs like the Aether
// scan: it probes the checked SNI-tab IPs against the checked decoy SNIs
// and pins the fastest passing pair as the primary SNISelectedIP/
// SNISelectedSNI so CoreManager/SpoofManager render their pools from the
// fresh selection and health ranks. A failed manual "Ping & use" row uses
// the same checked-matrix fallback scan. When Auto-Scan is on and BOTH the
// IP and SNI lists are empty, the scanner instead scans NekoGo's complete
// pre-built list (sni_autoscan_prebuilt.go) and appends every passing
// entry marked AutoAdded (a yellow star in the SNI tab).
//
// The checked-entry scanner is bounded (candidate caps + per-probe and
// overall budgets), shares the manual scanner's single-run slot and
// progress state, and treats every failure as non-fatal: when nothing
// passes, the scan is cancelled, or the budget expires without a success,
// the previous selection stays in force. For configured lists it never
// adds or removes list entries.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// 32 workers and the 64-IP / 200-SNI candidate caps match the engine's
	// endpoint/decoy pool limits, so the checked auto-scan can try the whole
	// configured pool instead of truncating it at 32 entries.
	sniAutoScanWorkers  = 32
	sniAutoScanMaxIPs   = 64
	sniAutoScanMaxSNIs  = 200
	sniAutoScanPairTime = 4 * time.Second
)

// sniAutoScanBudget bounds how long one scan stage may run. It is a var
// so tests can shorten a timeout case without sleeping.
var sniAutoScanBudget = 45 * time.Second

// sniAutoScanFallbackBudget bounds the cross-pool fallback (retry of
// transient failures, then the union of checked and pre-built pools).
var sniAutoScanFallbackBudget = 90 * time.Second

// SNI auto-scan strategies. The default (empty or "all") probes every
// candidate and pins the fastest passing pair; "first" stops as soon as a
// pair passes and pins that one.
const (
	sniAutoScanStrategyAll   = "all"
	sniAutoScanStrategyFirst = "first"
)

// sniAutoScanPickFirst reports whether the configured strategy is
// "pick first responding" rather than "scan everything then pick best".
func sniAutoScanPickFirst(settings Settings) bool {
	return settings.SNIAutoScanStrategy == sniAutoScanStrategyFirst
}

// errSNIAutoScanBusy reports that the shared SNI scanner slot is already
// occupied (a manual scan or another probe is draining).
var errSNIAutoScanBusy = errors.New("SNI scan already running")

const maxSNIAutoScanHistory = 50

// SNIAutoScanHistoryEntry is one SNI auto-scan run record kept
// newest-first, the SNI counterpart of AetherScanHistoryEntry. Trigger is
// startup | network | daily | manual | connect | ping.
type SNIAutoScanHistoryEntry struct {
	At        string `json:"at"`
	Trigger   string `json:"trigger"`
	IP        string `json:"ip,omitempty"`
	SNI       string `json:"sni,omitempty"`
	LatencyMs int    `json:"latencyMs,omitempty"`
	Probed    int    `json:"probed,omitempty"`
	Passed    int    `json:"passed,omitempty"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

// autoScanPairResult carries one completed probe plus the candidate
// positions used as a deterministic tie-break (lowest IP index, then
// lowest SNI index).
type autoScanPairResult struct {
	Result   SNIPairResult
	ipOrder  int
	sniOrder int
}

// autoScanProbePair is one explicit probe job. The connect-time precheck
// uses it to ping only the checked IP/SNI dimensions the user configured
// without materialising the full cross-product; matrix scans build the
// same shape from autoScanMatrixPairs.
type autoScanProbePair struct {
	IP, SNI           string
	ipOrder, sniOrder int
}

// autoScanPairKey identifies one normalized (IP, SNI) probe for deduping
// precheck pairs and skipping pairs already probed in the same run.
func autoScanPairKey(ip, sni string) string {
	return strings.TrimSpace(ip) + "\x00" + normalizeFakeSNI(sni)
}

// beginConnectAutoScan registers the current connect epoch's scan cancel
// hook so invalidateConnect (Disconnect / Cancel / Reconnect / shutdown)
// aborts in-flight probes instead of leaving Connect blocked. Returns
// ok=false when the connect was already invalidated.
func (a *App) beginConnectAutoScan(epoch uint64) (context.Context, func(), bool) {
	a.connMu.Lock()
	if !a.connBusy || a.connEpoch != epoch {
		a.connMu.Unlock()
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.connScanCancel = cancel
	a.connMu.Unlock()
	release := func() {
		cancel()
		a.connMu.Lock()
		a.connScanCancel = nil
		a.connMu.Unlock()
	}
	return ctx, release, true
}

// autoScanSNICandidates gathers the checked IPs and checked decoy SNIs
// (deduped, normalized, capped). When one dimension is empty it falls
// back to the profile's resolved spoof target so the scan still has a
// candidate without touching the user's lists. Unchecked entries are
// never probed.
func autoScanSNICandidates(p *Profile, settings Settings) ([]string, []string, error) {
	ips := autoScanCheckedIPs(settings.SNIIPs)
	snis := autoScanCheckedSNIs(settings.SNISNIs)
	if len(ips) > 0 && len(snis) > 0 {
		return ips, snis, nil
	}
	tip, tsni, _, err := resolveSNITarget(p, settings)
	if err != nil {
		return ips, snis, err
	}
	if len(ips) == 0 {
		if ip := strings.TrimSpace(tip); ip != "" {
			ips = append(ips, ip)
		}
	}
	if len(snis) == 0 {
		if sni := normalizeFakeSNI(tsni); sni != "" {
			snis = append(snis, sni)
		}
	}
	return ips, snis, nil
}

// autoScanHealthRank orders candidates so the scan spends its budget on
// likely-good entries first: measured passing entries (fastest first),
// other known passes, never-scanned entries (list order), then entries
// whose last probe failed (list order). Without stamps every entry
// shares the never-scanned rank, so list order is preserved.
func autoScanHealthRank(ok bool, ms int, at string) (rank, sortMs int) {
	switch {
	case ok && ms > 0:
		return 0, ms
	case ok:
		return 1, 0
	case at == "":
		return 2, 0
	default:
		return 3, 0
	}
}

func autoScanCheckedIPs(list []SNIIP) []string {
	return autoScanCheckedIPsCap(list, sniAutoScanMaxIPs)
}

// autoScanCheckedIPsCap is autoScanCheckedIPs with an explicit cap
// (capN <= 0 means every checked entry). The cross-pool fallback uses
// capN=0 so user entries beyond the engine pool limit are still tried.
func autoScanCheckedIPsCap(list []SNIIP, capN int) []string {
	type cand struct {
		value string
		rank  int
		ms    int
	}
	out := make([]cand, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, e := range list {
		if !e.IsSelected() {
			continue
		}
		ip := strings.TrimSpace(e.IP)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		rank, ms := autoScanHealthRank(e.LastOK, e.LastMs, e.LastAt)
		out = append(out, cand{value: ip, rank: rank, ms: ms})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].rank != out[j].rank {
			return out[i].rank < out[j].rank
		}
		return out[i].ms < out[j].ms
	})
	if capN > 0 && len(out) > capN {
		out = out[:capN]
	}
	values := make([]string, len(out))
	for i, c := range out {
		values[i] = c.value
	}
	return values
}

func autoScanCheckedSNIs(list []SNISNI) []string {
	return autoScanCheckedSNIsCap(list, sniAutoScanMaxSNIs)
}

// autoScanCheckedSNIsCap is autoScanCheckedSNIs with an explicit cap
// (capN <= 0 means every checked entry).
func autoScanCheckedSNIsCap(list []SNISNI, capN int) []string {
	type cand struct {
		value string
		rank  int
		ms    int
	}
	out := make([]cand, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, e := range list {
		if !e.IsSelected() {
			continue
		}
		host := normalizeFakeSNI(e.Host)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		rank, ms := autoScanHealthRank(e.LastOK, e.LastMs, e.LastAt)
		out = append(out, cand{value: host, rank: rank, ms: ms})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].rank != out[j].rank {
			return out[i].rank < out[j].rank
		}
		return out[i].ms < out[j].ms
	})
	if capN > 0 && len(out) > capN {
		out = out[:capN]
	}
	values := make([]string, len(out))
	for i, c := range out {
		values[i] = c.value
	}
	return values
}

// currentAutoScanTarget resolves the (IP, SNI) the engine would use right
// now: pinned/checked selection or the profile's own target. Empty when
// nothing resolvable is available yet.
func currentAutoScanTarget(p *Profile, settings Settings) (ip, sni string) {
	ip, sni, _, err := resolveSNITarget(p, settings)
	if err != nil {
		return "", ""
	}
	return strings.TrimSpace(ip), normalizeFakeSNI(sni)
}

// autoScanPrecheckPairs builds the connect-time precheck: every checked
// IP against the selected/fallback SNI and every checked SNI against the
// selected/fallback IP (both dimensions when both are configured, one
// dimension when only one is configured, or the resolved pair when no
// lists have checked entries). Deduped and capped by the checked-list
// candidates; unchecked entries never enter it.
func autoScanPrecheckPairs(checkedIPs, checkedSNIs []string, anchorIP, anchorSNI string, ips, snis []string) []autoScanProbePair {
	anchorIP = strings.TrimSpace(anchorIP)
	anchorSNI = normalizeFakeSNI(anchorSNI)
	if anchorIP == "" && len(ips) > 0 {
		anchorIP = strings.TrimSpace(ips[0])
	}
	if anchorSNI == "" && len(snis) > 0 {
		anchorSNI = normalizeFakeSNI(snis[0])
	}
	ipIdx := make(map[string]int, len(ips))
	for i, ip := range ips {
		ipIdx[strings.TrimSpace(ip)] = i
	}
	sniIdx := make(map[string]int, len(snis))
	for i, sni := range snis {
		sniIdx[normalizeFakeSNI(sni)] = i
	}
	indexOf := func(m map[string]int, key string, fallback int) int {
		if i, ok := m[key]; ok {
			return i
		}
		return fallback
	}
	seen := map[string]bool{}
	out := make([]autoScanProbePair, 0, len(checkedIPs)+len(checkedSNIs)+1)
	add := func(ip, sni string) {
		ip = strings.TrimSpace(ip)
		sni = normalizeFakeSNI(sni)
		if ip == "" || sni == "" {
			return
		}
		key := autoScanPairKey(ip, sni)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, autoScanProbePair{
			IP: ip, SNI: sni,
			ipOrder:  indexOf(ipIdx, ip, len(ips)),
			sniOrder: indexOf(sniIdx, sni, len(snis)),
		})
	}
	switch {
	case len(checkedIPs) > 0 && len(checkedSNIs) > 0:
		for _, ip := range checkedIPs {
			add(ip, anchorSNI)
		}
		for _, sni := range checkedSNIs {
			add(anchorIP, sni)
		}
	case len(checkedIPs) > 0:
		for _, ip := range checkedIPs {
			add(ip, anchorSNI)
		}
	case len(checkedSNIs) > 0:
		for _, sni := range checkedSNIs {
			add(anchorIP, sni)
		}
	default:
		add(anchorIP, anchorSNI)
	}
	return out
}

// autoScanMatrixPairs builds the checked IP x checked SNI probe matrix,
// skipping any pair already probed by the connect-time precheck.
func autoScanMatrixPairs(ips, snis []string, skip map[string]bool) []autoScanProbePair {
	out := make([]autoScanProbePair, 0, len(ips)*len(snis))
	for i, ip := range ips {
		for j, sni := range snis {
			if skip != nil && skip[autoScanPairKey(ip, sni)] {
				continue
			}
			out = append(out, autoScanProbePair{IP: ip, SNI: sni, ipOrder: i, sniOrder: j})
		}
	}
	return out
}

// runAutoScanStage probes one bounded stage through the shared scanner
// state. aborted=true means the owning Connect was invalidated (Disconnect
// / Reconnect / shutdown), not a manual scan cancel.
func (a *App) runAutoScanStage(parent context.Context, epoch uint64, pairs []autoScanProbePair, stopOnFirst bool) (results []autoScanPairResult, scanErr error, aborted bool) {
	stageCtx, cancel := context.WithTimeout(parent, sniAutoScanBudget)
	defer cancel()
	results, scanErr = a.runSNIAutoScanProbePairsMode(stageCtx, pairs, stopOnFirst)
	if parent.Err() != nil || !a.connectCurrent(epoch) {
		return nil, nil, true
	}
	return results, scanErr, false
}

// autoScanSNIOnConnect runs the connect-time scanner. It first pings the
// checked entries in whichever dimensions the user configured (IP, SNI,
// or both); when every precheck passes no full scan is needed. A failed
// or incomplete precheck starts the Aether-style checked IP x SNI matrix
// scan, and the fastest passing pair is pinned. It returns
// errConnectAborted only when Connect itself was invalidated; every scan
// failure/cancel/timeout is logged and the connect continues with the
// prior selection.
func (a *App) autoScanSNIOnConnect(p *Profile, settings Settings, epoch uint64) error {
	if sniAutoScanPrebuiltPending(settings) {
		return a.autoScanPrebuiltOnConnect(p, settings, epoch)
	}
	ctx, release, ok := a.beginConnectAutoScan(epoch)
	if !ok {
		return errConnectAborted
	}
	defer release()
	emit := func(level, msg string) { a.emitLog("spoof", level, msg) }

	// Stage 1: check the checked entries the user configured. With both
	// dimensions present every checked IP is pinged against the
	// selected/fallback SNI and every checked SNI against the
	// selected/fallback IP; with only one dimension present only that
	// dimension is pinged. Any failure (or an incomplete/timed-out
	// precheck) starts the full scan below.
	ips, snis, _ := autoScanSNICandidates(p, settings)
	curIP, curSNI := currentAutoScanTarget(p, settings)
	checkedIPs := autoScanCheckedIPs(settings.SNIIPs)
	checkedSNIs := autoScanCheckedSNIs(settings.SNISNIs)
	prePairs := autoScanPrecheckPairs(checkedIPs, checkedSNIs, curIP, curSNI, ips, snis)
	var preResults []autoScanPairResult
	preTimedOut := false
	if len(prePairs) > 0 {
		emit("info", fmt.Sprintf("SNI auto-scan: checking %d selected IP/SNI pair(s) (%d checked IP(s), %d checked SNI(s))",
			len(prePairs), len(checkedIPs), len(checkedSNIs)))
		pickFirst := sniAutoScanPickFirst(settings)
		results, scanErr, aborted := a.runAutoScanStage(ctx, epoch, prePairs, pickFirst)
		if aborted {
			return errConnectAborted
		}
		if errors.Is(scanErr, errSNIAutoScanBusy) {
			emit("warn", "SNI auto-scan skipped: a scan is already running")
			return nil
		}
		preResults = results
		preTimedOut = errors.Is(scanErr, context.DeadlineExceeded)
		// Stamp the precheck outcomes on the checked rows without changing
		// the pins yet: a failed precheck may be replaced by the full scan.
		if len(preResults) > 0 {
			if _, perr := a.persistAutoScanResults(preResults, autoScanPairResult{}, false); perr != nil {
				emit("error", fmt.Sprintf("SNI auto-scan: save result failed: %v", perr))
			}
		}
		if errors.Is(scanErr, context.Canceled) {
			emit("info", "SNI auto-scan cancelled; keeping the current selection")
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, len(preResults), countAutoScanPassed(preResults), "cancelled")
			return nil
		}
		if ctx.Err() != nil || !a.connectCurrent(epoch) {
			return errConnectAborted
		}
		if len(preResults) == 0 && preTimedOut {
			emit("warn", "SNI auto-scan timed out checking the selected IP/SNI; keeping the current selection")
			return nil
		}
		// Pick-first stops at the first passing pair: pin it and skip the
		// full matrix scan. Scan-all keeps the existing "all prechecks pass"
		// shortcut so a healthy selection avoids the full scan too.
		if pickFirst && countAutoScanPassed(preResults) > 0 {
			best, _ := pickBestAutoScanPair(preResults)
			applied, perr := a.persistAutoScanResults(preResults, best, true)
			if perr != nil {
				emit("error", fmt.Sprintf("SNI auto-scan: save result failed: %v", perr))
				return nil
			}
			if applied {
				emit("info", fmt.Sprintf("SNI auto-scan selected %s / %s (%d ms; first responding; skipping full scan)",
					best.Result.IP, best.Result.SNI, best.Result.LatencyMs))
				a.recordSNIAutoScanHistory("connect", best, true, len(preResults), countAutoScanPassed(preResults), "")
			} else {
				emit("warn", fmt.Sprintf("SNI auto-scan best %s / %s changed during the scan; keeping the current selection",
					best.Result.IP, best.Result.SNI))
				a.recordSNIAutoScanHistory("connect", best, false, len(preResults), countAutoScanPassed(preResults), "selection changed during scan")
			}
			return nil
		}
		if len(preResults) == len(prePairs) && !preTimedOut && countAutoScanPassed(preResults) == len(preResults) {
			best, _ := pickBestAutoScanPair(preResults)
			emit("info", fmt.Sprintf("SNI auto-scan: %d selected IP/SNI check(s) OK (fastest %s / %s, %d ms); skipping full scan",
				len(preResults), best.Result.IP, best.Result.SNI, best.Result.LatencyMs))
			a.recordSNIAutoScanHistory("connect", best, true, len(preResults), len(preResults), "")
			return nil
		}
		if len(preResults) > 0 {
			emit("warn", fmt.Sprintf("SNI auto-scan: selected IP/SNI check had %d/%d passing; scanning checked candidates",
				countAutoScanPassed(preResults), len(preResults)))
		}
	}

	// Stage 2: the precheck failed or could not complete. Reload the
	// settings so precheck stamps and any edit made while it ran feed the
	// health ordering, then probe the remaining checked IP x SNI matrix.
	// Pairs already probed in Stage 1 are excluded and their passing
	// outcomes are merged back before picking the best pair, so a healthy
	// IP-only or SNI-only selection is still applied.
	settings = a.store.GetSettings()
	ips, snis, candErr := autoScanSNICandidates(p, settings)
	if len(ips) == 0 || len(snis) == 0 {
		msg := "SNI auto-scan: no checked IP/SNI candidates to probe; keeping the current selection"
		if candErr != nil {
			msg += fmt.Sprintf(" (%v)", candErr)
		}
		emit("warn", msg)
		return nil
	}
	skip := make(map[string]bool, len(preResults))
	for _, r := range preResults {
		skip[autoScanPairKey(r.Result.IP, r.Result.SNI)] = true
	}
	stagePairs := autoScanMatrixPairs(ips, snis, skip)
	stage2Results := []autoScanPairResult{}
	var stage2Err error
	if len(stagePairs) > 0 {
		emit("info", fmt.Sprintf("SNI auto-scan probing %d IP(s) x %d SNI(s) (%d pairs)", len(ips), len(snis), len(stagePairs)))
		results, scanErr, aborted := a.runAutoScanStage(ctx, epoch, stagePairs, sniAutoScanPickFirst(settings))
		if aborted {
			return errConnectAborted
		}
		if errors.Is(scanErr, errSNIAutoScanBusy) {
			emit("warn", "SNI auto-scan skipped: a scan is already running")
			return nil
		}
		stage2Results = results
		stage2Err = scanErr
		if errors.Is(scanErr, context.Canceled) {
			emit("info", "SNI auto-scan cancelled; keeping the current selection")
			probed := len(preResults) + len(stage2Results)
			passed := countAutoScanPassed(preResults) + countAutoScanPassed(stage2Results)
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, probed, passed, "cancelled")
			return nil
		}
		if ctx.Err() != nil || !a.connectCurrent(epoch) {
			return errConnectAborted
		}
	}
	merged := make([]autoScanPairResult, 0, len(preResults)+len(stage2Results))
	merged = append(merged, preResults...)
	merged = append(merged, stage2Results...)
	if len(merged) == 0 {
		emit("warn", "SNI auto-scan: no other checked IP/SNI to try; keeping the current selection")
		return nil
	}
	timedOut := errors.Is(stage2Err, context.DeadlineExceeded) || (preTimedOut && len(preResults) < len(prePairs))

	best, hasBest := pickBestAutoScanPair(merged)
	if !hasBest {
		// Exhaustive cross-pool fallback: retry transient failures once,
		// then widen to the union of every selected checked entry, the
		// resolved candidates and the pre-built lists (with anchored
		// dimension sweeps) before giving up on the checked pool.
		fb := a.autoScanFallbackPools(ctx, settings, ips, snis, merged, sniAutoScanPickFirst(settings), emit, func() bool {
			return ctx.Err() != nil || !a.connectCurrent(epoch)
		})
		if fb.Aborted {
			return errConnectAborted
		}
		if fb.Busy {
			emit("warn", "SNI auto-scan skipped: a scan is already running")
			return nil
		}
		if fb.Cancelled {
			emit("info", "SNI auto-scan cancelled; keeping the current selection")
			probed := len(merged) + len(fb.Results)
			passed := countAutoScanPassed(merged) + countAutoScanPassed(fb.Results)
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, probed, passed, "cancelled")
			return nil
		}
		if fb.TimedOut {
			timedOut = true
		}
		merged = append(merged, fb.Results...)
		best, hasBest = pickBestAutoScanPair(merged)
	}
	applied, err := a.persistAutoScanResults(merged, best, hasBest)
	if err != nil {
		emit("error", fmt.Sprintf("SNI auto-scan: save results failed: %v", err))
		a.recordSNIAutoScanHistory("connect", best, false, len(merged), countAutoScanPassed(merged), fmt.Sprintf("save results failed: %v", err))
		return nil
	}
	okCount := countAutoScanPassed(merged)
	if !hasBest {
		if timedOut {
			emit("warn", fmt.Sprintf("SNI auto-scan timed out after %d probe(s); no working pair, keeping the current selection", len(merged)))
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, len(merged), okCount, "timed out; no working pair")
		} else {
			emit("warn", fmt.Sprintf("SNI auto-scan: %d pair(s) probed, none passed; keeping the current selection", len(merged)))
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, len(merged), okCount, "no passing pair")
		}
		return nil
	}
	if applied {
		emit("info", fmt.Sprintf("SNI auto-scan selected %s / %s (%d ms; %d/%d probes passed)",
			best.Result.IP, best.Result.SNI, best.Result.LatencyMs, okCount, len(merged)))
		a.recordSNIAutoScanHistory("connect", best, true, len(merged), okCount, "")
	} else {
		emit("warn", fmt.Sprintf("SNI auto-scan best %s / %s changed during the scan; keeping the current selection",
			best.Result.IP, best.Result.SNI))
		a.recordSNIAutoScanHistory("connect", best, false, len(merged), okCount, "selection changed during scan")
	}
	return nil
}

// autoScanAfterFailedPing runs the same opt-in search after a manual
// "Ping & use" row failed: probe the checked IPs x checked decoy SNIs and
// pin the fastest passing pair. Nothing changes when the option is off,
// there is nothing to try, or no pair passes. Callers must have released
// the single-probe scan slot this function is about to claim.
func (a *App) autoScanAfterFailedPing(startedIP, startedSNI string) (autoScanPairResult, bool) {
	settings := a.store.GetSettings()
	if !settings.SNIAutoScanOnConnect {
		return autoScanPairResult{}, false
	}
	if sniAutoScanPrebuiltPending(settings) {
		return a.autoScanPrebuiltAfterFailedPing(startedIP, startedSNI)
	}
	startedIP = strings.TrimSpace(startedIP)
	startedSNI = normalizeFakeSNI(startedSNI)
	ips := autoScanCheckedIPs(settings.SNIIPs)
	snis := autoScanCheckedSNIs(settings.SNISNIs)
	if len(ips) == 0 || len(snis) == 0 {
		return autoScanPairResult{}, false
	}
	if len(ips) == 1 && len(snis) == 1 && ips[0] == startedIP && snis[0] == startedSNI {
		return autoScanPairResult{}, false
	}
	a.emitLog("spoof", "warn", fmt.Sprintf("SNI auto-scan: ping %s / %s failed; probing %d IP(s) x %d SNI(s) for another pair",
		startedIP, startedSNI, len(ips), len(snis)))
	stageCtx, cancel := context.WithTimeout(context.Background(), sniAutoScanBudget)
	defer cancel()
	results, scanErr := a.runSNIAutoScanProbesSkipMode(stageCtx, ips, snis, startedIP, startedSNI, sniAutoScanPickFirst(settings))
	if errors.Is(scanErr, errSNIAutoScanBusy) {
		a.emitLog("spoof", "warn", "SNI auto-scan skipped after failed ping: a scan is already running")
		return autoScanPairResult{}, false
	}
	if errors.Is(scanErr, context.Canceled) {
		a.emitLog("spoof", "info", "SNI auto-scan cancelled after failed ping; keeping the current selection")
		a.recordSNIAutoScanHistory("ping", autoScanPairResult{}, false, len(results), countAutoScanPassed(results), "cancelled")
		return autoScanPairResult{}, false
	}
	best, hasBest := pickBestAutoScanPair(results)
	fallbackTimedOut := false
	if !hasBest {
		emit := func(level, msg string) { a.emitLog("spoof", level, msg) }
		fb := a.autoScanFallbackPools(context.Background(), settings, ips, snis, results, sniAutoScanPickFirst(settings), emit, nil)
		if fb.Busy {
			a.emitLog("spoof", "warn", "SNI auto-scan skipped after failed ping: a scan is already running")
			return autoScanPairResult{}, false
		}
		if fb.Cancelled {
			a.emitLog("spoof", "info", "SNI auto-scan cancelled after failed ping; keeping the current selection")
			a.recordSNIAutoScanHistory("ping", autoScanPairResult{}, false, len(results)+len(fb.Results),
				countAutoScanPassed(results)+countAutoScanPassed(fb.Results), "cancelled")
			return autoScanPairResult{}, false
		}
		fallbackTimedOut = fb.TimedOut
		results = append(results, fb.Results...)
		best, hasBest = pickBestAutoScanPair(results)
	}
	applied, err := a.persistAutoScanResults(results, best, hasBest)
	if err != nil {
		a.emitLog("spoof", "error", fmt.Sprintf("SNI auto-scan: save results failed: %v", err))
		a.recordSNIAutoScanHistory("ping", best, false, len(results), countAutoScanPassed(results), fmt.Sprintf("save results failed: %v", err))
		return autoScanPairResult{}, false
	}
	if !hasBest {
		msg := fmt.Sprintf("SNI auto-scan after failed ping: %d pair(s) probed, none passed; keeping the current selection", len(results))
		errText := "no passing pair"
		if fallbackTimedOut {
			msg = fmt.Sprintf("SNI auto-scan after failed ping timed out after %d probe(s); no working pair, keeping the current selection", len(results))
			errText = "timed out; no working pair"
		}
		a.emitLog("spoof", "warn", msg)
		a.recordSNIAutoScanHistory("ping", autoScanPairResult{}, false, len(results), countAutoScanPassed(results), errText)
		return autoScanPairResult{}, false
	}
	if !applied {
		a.emitLog("spoof", "warn", fmt.Sprintf("SNI auto-scan best %s / %s changed during the ping fallback scan; keeping the current selection",
			best.Result.IP, best.Result.SNI))
		a.recordSNIAutoScanHistory("ping", best, false, len(results), countAutoScanPassed(results), "selection changed during scan")
		return autoScanPairResult{}, false
	}
	a.emitLog("spoof", "info", fmt.Sprintf("SNI auto-scan selected %s / %s (%d ms) after failed ping",
		best.Result.IP, best.Result.SNI, best.Result.LatencyMs))
	a.recordSNIAutoScanHistory("ping", best, true, len(results), countAutoScanPassed(results), "")
	return best, true
}

// runSNIAutoScanProbes probes every (ip, sni) pair with bounded workers,
// sharing sniScanState with the manual scanner so the two can never
// overlap and the UI sees live progress. Probes cut short by the scan
// context's cancellation/timeout are dropped rather than reported as
// failures, so cancellation never stamps a working row as dead.
func (a *App) runSNIAutoScanProbes(parent context.Context, ips, snis []string) ([]autoScanPairResult, error) {
	return a.runSNIAutoScanProbesSkip(parent, ips, snis, "", "")
}

// runSNIAutoScanProbesSkip is runSNIAutoScanProbes minus one pair (the
// pair whose failed ping triggered the search), so the scan always looks
// for a different SNI/IP combination and does not retry the probe that
// just failed.
func (a *App) runSNIAutoScanProbesSkip(parent context.Context, ips, snis []string, skipIP, skipSNI string) ([]autoScanPairResult, error) {
	return a.runSNIAutoScanProbesSkipMode(parent, ips, snis, skipIP, skipSNI, false)
}

func (a *App) runSNIAutoScanProbesSkipMode(parent context.Context, ips, snis []string, skipIP, skipSNI string, stopOnFirst bool) ([]autoScanPairResult, error) {
	var skip map[string]bool
	if skipIP != "" && skipSNI != "" {
		skip = map[string]bool{autoScanPairKey(skipIP, skipSNI): true}
	}
	return a.runSNIAutoScanProbePairsMode(parent, autoScanMatrixPairs(ips, snis, skip), stopOnFirst)
}

// runSNIAutoScanProbePairs probes one explicit list of pairs with bounded
// workers, sharing sniScanState with the manual scanner so the two can
// never overlap and the UI sees live progress. Probes cut short by the
// scan context's cancellation/timeout are dropped rather than reported
// as failures, so cancellation never stamps a working row as dead.
func (a *App) runSNIAutoScanProbePairs(parent context.Context, pairs []autoScanProbePair) ([]autoScanPairResult, error) {
	return a.runSNIAutoScanProbePairsMode(parent, pairs, false)
}

// runSNIAutoScanProbePairsMode is runSNIAutoScanProbePairs with the
// strategy switch: stopOnFirst stops dispatching new pairs as soon as a
// probe passes (pick-first-responding), while the default probes every
// pair so the caller can pick the fastest (scan-all-then-best). Probes
// already in flight when the first pass lands still complete and are
// returned, so the caller can pin the fastest of that small batch.
func (a *App) runSNIAutoScanProbePairsMode(parent context.Context, pairs []autoScanProbePair, stopOnFirst bool) ([]autoScanPairResult, error) {
	total := len(pairs)
	if total == 0 {
		return nil, nil
	}
	sniScanState.mu.Lock()
	if sniScanState.running {
		sniScanState.mu.Unlock()
		return nil, errSNIAutoScanBusy
	}
	ctx, cancel := context.WithCancel(parent)
	sniScanState.running = true
	sniScanState.cancel = cancel
	sniScanState.done = 0
	sniScanState.total = total
	sniScanState.last = ""
	sniScanState.mu.Unlock()
	defer func() {
		cancel()
		sniScanState.mu.Lock()
		sniScanState.running = false
		sniScanState.cancel = nil
		sniScanState.mu.Unlock()
	}()

	jobs := make(chan autoScanProbePair)
	results := make(chan autoScanPairResult, total)
	// found is closed on the first passing probe in pick-first mode so the
	// dispatcher stops handing out new pairs; workers finish what is in
	// flight and then drain. It is independent of ctx so a strategy stop is
	// not reported as a cancellation.
	found := make(chan struct{})
	var foundOnce sync.Once
	var wg sync.WaitGroup
	for w := 0; w < sniAutoScanWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				r := probeOnePairTimeout(ctx, j.IP, j.SNI, sniAutoScanPairTime)
				if ctx.Err() != nil {
					return
				}
				results <- autoScanPairResult{Result: r, ipOrder: j.ipOrder, sniOrder: j.sniOrder}
				sniScanState.mu.Lock()
				sniScanState.done++
				sniScanState.last = j.IP + " / " + j.SNI
				sniScanState.mu.Unlock()
				if stopOnFirst && r.OK {
					foundOnce.Do(func() { close(found) })
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, p := range pairs {
			select {
			case <-ctx.Done():
				return
			case <-found:
				return
			case jobs <- p:
			}
		}
	}()
	wg.Wait()
	close(results)
	out := make([]autoScanPairResult, 0, total)
	for r := range results {
		out = append(out, r)
	}
	return out, ctx.Err()
}

// pickBestAutoScanPair chooses the fastest passing pair. Latency ties
// are broken by candidate order (first checked IP, then first checked
// SNI) so the result is deterministic regardless of worker completion
// order. Non-positive latencies rank after every measured success.
func pickBestAutoScanPair(results []autoScanPairResult) (autoScanPairResult, bool) {
	var best autoScanPairResult
	found := false
	for _, r := range results {
		if !r.Result.OK {
			continue
		}
		if !found || autoScanPairBetter(r, best) {
			best = r
			found = true
		}
	}
	return best, found
}

func autoScanPairBetter(cand, cur autoScanPairResult) bool {
	cLat, bLat := autoScanLatencyRank(cand.Result.LatencyMs), autoScanLatencyRank(cur.Result.LatencyMs)
	if cLat != bLat {
		return cLat < bLat
	}
	if cand.ipOrder != cur.ipOrder {
		return cand.ipOrder < cur.ipOrder
	}
	if cand.sniOrder != cur.sniOrder {
		return cand.sniOrder < cur.sniOrder
	}
	if cand.Result.IP != cur.Result.IP {
		return cand.Result.IP < cur.Result.IP
	}
	return cand.Result.SNI < cur.Result.SNI
}

func autoScanLatencyRank(ms int) int {
	if ms <= 0 {
		return int(^uint(0) >> 1)
	}
	return ms
}

// persistAutoScanResults stamps the matching existing checked rows (best
// result per IP / per normalized SNI) and pins the winning pair when it
// is still present and checked (or is a loose fallback target). For the
// checked-entry flow entries are never added, removed, checked, unchecked
// or renamed (the both-lists-empty pre-built flow uses
// persistPrebuiltAutoScanResults, which does append passing entries).
func (a *App) persistAutoScanResults(results []autoScanPairResult, best autoScanPairResult, hasBest bool) (bool, error) {
	byIP := make(map[string]SNIPairResult, len(results))
	bySNI := make(map[string]SNIPairResult, len(results))
	for _, r := range results {
		keepBestSNIResult(byIP, r.Result.IP, r.Result)
		keepBestSNIResult(bySNI, r.Result.SNI, r.Result)
	}
	now := time.Now().Format(time.RFC3339)
	applied := false
	err := a.store.UpdateSNI(func(s *Settings) {
		for i := range s.SNIIPs {
			if !s.SNIIPs[i].IsSelected() {
				continue
			}
			if r, ok := byIP[strings.TrimSpace(s.SNIIPs[i].IP)]; ok {
				stampSpoofIPResult(&s.SNIIPs[i], r, now)
			}
		}
		for i := range s.SNISNIs {
			if !s.SNISNIs[i].IsSelected() {
				continue
			}
			if r, ok := bySNI[normalizeFakeSNI(s.SNISNIs[i].Host)]; ok {
				stampSpoofSNIResult(&s.SNISNIs[i], r, now)
			}
		}
		if hasBest && autoScanPairStillSelectable(s, best.Result.IP, best.Result.SNI) {
			s.SNISelectedIP = best.Result.IP
			s.SNISelectedSNI = best.Result.SNI
			applied = true
		}
	})
	if err != nil {
		return false, err
	}
	return applied, nil
}

// autoScanPairStillSelectable keeps a selection change from pinning a
// row the user unchecked or removed while the scan was running. A value
// absent from the list is allowed (profile-derived fallback / legacy
// loose pin, matching spoofPinIP/spoofPinSNI).
func autoScanPairStillSelectable(s *Settings, ip, sni string) bool {
	pinIP := strings.TrimSpace(ip)
	ipPresent, ipChecked := false, false
	for _, e := range s.SNIIPs {
		if strings.TrimSpace(e.IP) != pinIP {
			continue
		}
		ipPresent = true
		if e.IsSelected() {
			ipChecked = true
		}
	}
	if ipPresent && !ipChecked {
		return false
	}
	pinSNI := normalizeFakeSNI(sni)
	sniPresent, sniChecked := false, false
	for _, e := range s.SNISNIs {
		if normalizeFakeSNI(e.Host) != pinSNI {
			continue
		}
		sniPresent = true
		if e.IsSelected() {
			sniChecked = true
		}
	}
	if sniPresent && !sniChecked {
		return false
	}
	return true
}

// countAutoScanPassed counts the passing pairs in one completed scan so
// history records how much of the checked pool was healthy even when no
// pair could be applied.
func countAutoScanPassed(results []autoScanPairResult) int {
	n := 0
	for _, r := range results {
		if r.Result.OK {
			n++
		}
	}
	return n
}

// recordSNIAutoScanHistory stores one newest-first auto-scan run record,
// capped like the Aether scan history. Called from every automatic path
// (connect, failed ping and the scheduler); trigger is startup | network
// | daily | connect | ping.
func (a *App) recordSNIAutoScanHistory(trigger string, best autoScanPairResult, ok bool, probed, passed int, errMsg string) {
	if a == nil || a.store == nil {
		return
	}
	if passed < 0 {
		passed = 0
	}
	entry := SNIAutoScanHistoryEntry{
		At:        time.Now().UTC().Format(time.RFC3339),
		Trigger:   trigger,
		IP:        best.Result.IP,
		SNI:       best.Result.SNI,
		LatencyMs: best.Result.LatencyMs,
		Probed:    probed,
		Passed:    passed,
		OK:        ok,
		Error:     errMsg,
	}
	if err := a.store.UpdateSNIAutoScanHistory(func(list []SNIAutoScanHistoryEntry) []SNIAutoScanHistoryEntry {
		out := append([]SNIAutoScanHistoryEntry{entry}, list...)
		if len(out) > maxSNIAutoScanHistory {
			out = out[:maxSNIAutoScanHistory]
		}
		return out
	}); err != nil {
		a.emitLog("spoof", "warn", fmt.Sprintf("SNI auto-scan: could not save history: %v", err))
	}
}

// SNIAutoScanHistory returns the newest-first auto-scan run history.
func (a *App) SNIAutoScanHistory() ([]SNIAutoScanHistoryEntry, error) {
	if a == nil || a.store == nil {
		return []SNIAutoScanHistoryEntry{}, nil
	}
	hist := a.store.GetSettings().SNIAutoScanHistory
	if hist == nil {
		return []SNIAutoScanHistoryEntry{}, nil
	}
	return cloneSlice(hist), nil
}
