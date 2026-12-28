package main

// sni_autoscan_prebuilt.go — the both-lists-empty SNI auto-scan flow.
//
// When SNIAutoScanOnConnect is on and BOTH the IP and decoy-SNI lists
// are empty, the scanner does not fall back to a single profile target:
// it probes NekoGo's complete embedded pre-built list (sni_prebuilt.go)
// with no checked-list candidate cap, appends every passing IP/SNI to
// the corresponding list with AutoAdded=true (the SNI tab draws a yellow
// star beside those rows), stamps them, and pins the fastest passing
// pair. With any entry present in either list the existing checked-entry
// flow in sni_autoscan.go runs unchanged.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// sniPrebuiltAutoScanBudget bounds the whole pre-built scan. The pre-built
// SNI list is much larger than the 32-entry checked-list cap, so it gets
// its own budget instead of the shorter checked-matrix budget. It is a var
// so tests can shorten a timeout case without sleeping.
var sniPrebuiltAutoScanBudget = 60 * time.Second

// prebuiltScanOutcome reports what one both-empty pre-built scan found.
type prebuiltScanOutcome struct {
	Best      autoScanPairResult
	HasBest   bool
	Applied   bool
	AddedIPs  int
	AddedSNIs int
	Probed    int
	Passed    int
	Cancelled bool
	Busy      bool
	TimedOut  bool
	Err       error
}

func cleanPrebuiltIPs(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, raw := range list {
		ip := strings.TrimSpace(raw)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		out = append(out, ip)
	}
	return out
}

func cleanPrebuiltSNIs(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, raw := range list {
		host := normalizeFakeSNI(raw)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, host)
	}
	return out
}

// autoScanPrebuiltCandidatePairs builds one anchor pass over the complete
// pre-built lists: every pre-built IP against anchorSNI and every pre-built
// SNI against anchorIP. Pairs are deduped only within the pass and against
// already-probed pairs, never capped at the 32-entry checked-list limit.
func autoScanPrebuiltCandidatePairs(ips, snis []string, anchorIP, anchorSNI string, skip map[string]bool) []autoScanProbePair {
	anchorIP = strings.TrimSpace(anchorIP)
	anchorSNI = normalizeFakeSNI(anchorSNI)
	if anchorIP == "" || anchorSNI == "" {
		return nil
	}
	ipIdx := make(map[string]int, len(ips))
	for i, ip := range ips {
		ipIdx[strings.TrimSpace(ip)] = i
	}
	sniIdx := make(map[string]int, len(snis))
	for i, sni := range snis {
		sniIdx[normalizeFakeSNI(sni)] = i
	}
	anchorIPOrder := len(ips)
	if i, ok := ipIdx[anchorIP]; ok {
		anchorIPOrder = i
	}
	anchorSNIOrder := len(snis)
	if i, ok := sniIdx[anchorSNI]; ok {
		anchorSNIOrder = i
	}
	out := make([]autoScanProbePair, 0, len(ips)+len(snis))
	seen := make(map[string]bool, len(ips)+len(snis))
	add := func(ip, sni string, ipOrder, sniOrder int) {
		key := autoScanPairKey(ip, sni)
		if skip[key] || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, autoScanProbePair{IP: ip, SNI: sni, ipOrder: ipOrder, sniOrder: sniOrder})
	}
	for i, ip := range ips {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		add(ip, anchorSNI, i, anchorSNIOrder)
	}
	for j, sni := range snis {
		sni = normalizeFakeSNI(sni)
		if sni == "" {
			continue
		}
		add(anchorIP, sni, anchorIPOrder, j)
	}
	return out
}

func autoScanResultKeys(results []autoScanPairResult) map[string]bool {
	keys := make(map[string]bool, len(results))
	for _, r := range results {
		keys[autoScanPairKey(r.Result.IP, r.Result.SNI)] = true
	}
	return keys
}

func hasPassingAutoScanResult(results []autoScanPairResult) bool {
	for _, r := range results {
		if r.Result.OK {
			return true
		}
	}
	return false
}

// autoScanRetryableErrorKind reports whether a failed probe may be a
// transient network hiccup (timeout, reset, network) rather than a
// deterministic certificate/name rejection or a refused port. Only these
// failures get one retry pass before widening to the fallback pool.
func autoScanRetryableErrorKind(kind string) bool {
	switch kind {
	case "timeout", "reset", "network":
		return true
	}
	return false
}

// retryableAutoScanPairs extracts the failed pairs worth one retry from a
// completed result set, deduped and in first-seen order.
func retryableAutoScanPairs(results []autoScanPairResult) []autoScanProbePair {
	seen := make(map[string]bool)
	out := make([]autoScanProbePair, 0)
	for _, r := range results {
		if r.Result.OK || !autoScanRetryableErrorKind(r.Result.ErrorKind) {
			continue
		}
		key := autoScanPairKey(r.Result.IP, r.Result.SNI)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, autoScanProbePair{
			IP: r.Result.IP, SNI: r.Result.SNI,
			ipOrder: r.ipOrder, sniOrder: r.sniOrder,
		})
	}
	return out
}

// scanPrebuiltCandidates is the anchored pool scan shared by the
// both-lists-empty pre-built flow and the checked-list cross-pool fallback.
//
// It first probes the diagonal (ips[i], snis[i]) pairs. When one passes,
// scan-all sweeps every IP against that working SNI and every SNI against
// that working IP (plus the fastest-IP x fastest-SNI cross pair), so every
// candidate in both lists is tested against a known-good counterpart. If
// the diagonal has no pass it probes the remaining matrix until a working
// anchor appears and sweeps from it; if nothing passes it retries the
// transient failures once. Every attempt is skipped if its key is already
// in skip or was probed in an earlier wave. timedOut is sticky; completed
// results are always returned.
func (a *App) scanPrebuiltCandidates(parent context.Context, ips, snis []string, pickFirst bool, skip map[string]bool, emit func(level, msg string), abortedCheck func() bool, pairLabel string) (results []autoScanPairResult, timedOut, cancelled, busy, aborted bool) {
	if len(ips) == 0 || len(snis) == 0 {
		return nil, false, false, false, false
	}
	if pairLabel == "" {
		pairLabel = "pair(s)"
	}
	probed := make(map[string]bool, len(skip))
	for k, v := range skip {
		if v {
			probed[k] = true
		}
	}
	ipOrder := make(map[string]int, len(ips))
	for i, ip := range ips {
		ipOrder[strings.TrimSpace(ip)] = i
	}
	sniOrder := make(map[string]int, len(snis))
	for j, sni := range snis {
		sniOrder[normalizeFakeSNI(sni)] = j
	}
	pairFor := func(ip, sni string) autoScanProbePair {
		ip = strings.TrimSpace(ip)
		sni = normalizeFakeSNI(sni)
		io, ok := ipOrder[ip]
		if !ok {
			io = len(ips)
		}
		so, ok := sniOrder[sni]
		if !ok {
			so = len(snis)
		}
		return autoScanProbePair{IP: ip, SNI: sni, ipOrder: io, sniOrder: so}
	}
	stopped := false
	run := func(pairs []autoScanProbePair, stopOnFirst bool) {
		if stopped || parent.Err() != nil {
			return
		}
		filtered := make([]autoScanProbePair, 0, len(pairs))
		seen := make(map[string]bool, len(pairs))
		for _, p := range pairs {
			if p.IP == "" || p.SNI == "" {
				continue
			}
			key := autoScanPairKey(p.IP, p.SNI)
			if probed[key] || seen[key] {
				continue
			}
			seen[key] = true
			filtered = append(filtered, p)
		}
		if len(filtered) == 0 {
			return
		}
		if emit != nil {
			emit("info", fmt.Sprintf("SNI auto-scan: probing %d %s", len(filtered), pairLabel))
		}
		res, err := a.runSNIAutoScanProbePairsMode(parent, filtered, stopOnFirst)
		if abortedCheck != nil && abortedCheck() {
			aborted = true
			stopped = true
		}
		for _, r := range res {
			probed[autoScanPairKey(r.Result.IP, r.Result.SNI)] = true
		}
		results = append(results, res...)
		if aborted {
			return
		}
		switch {
		case errors.Is(err, errSNIAutoScanBusy):
			busy = true
			stopped = true
		case errors.Is(err, context.Canceled):
			cancelled = true
			stopped = true
		case errors.Is(err, context.DeadlineExceeded):
			timedOut = true
			stopped = true
		}
	}
	anchorSweep := func() {
		if stopped {
			return
		}
		anchor, ok := pickBestAutoScanPair(results)
		if !ok {
			return
		}
		run(autoScanPrebuiltCandidatePairs(ips, snis, anchor.Result.IP, anchor.Result.SNI, probed), false)
		if stopped || pickFirst {
			return
		}
		// Combine the fastest measured IP with the fastest measured SNI so
		// scan-all pins the best actual pair, not just the anchor pair.
		if best, ok := pickBestAutoScanPair(results); ok {
			run([]autoScanProbePair{pairFor(best.Result.IP, best.Result.SNI)}, false)
		}
	}

	limit := len(ips)
	if len(snis) < limit {
		limit = len(snis)
	}
	diag := make([]autoScanProbePair, 0, limit)
	for i := 0; i < limit; i++ {
		diag = append(diag, pairFor(ips[i], snis[i]))
	}
	run(diag, pickFirst)
	if !stopped && pickFirst && hasPassingAutoScanResult(results) {
		stopped = true
	}
	if !stopped && !pickFirst && hasPassingAutoScanResult(results) {
		anchorSweep()
	}
	if !stopped && !hasPassingAutoScanResult(results) {
		// Diagonal had no working pair. Rather than materialising the
		// whole ips x snis Cartesian product, sweep a few spread-out
		// anchor SNIs against every IP first (SNI validity is mostly
		// all-or-nothing across Cloudflare edges while edge reachability
		// varies per IP), then a few spread-out anchor IPs against every
		// SNI. Once any pair passes, the anchored sweep tests both full
		// dimensions from it.
		sniAnchors := autoScanAnchorIndices(len(snis), prebuiltAnchorSNIs)
		ipAnchors := autoScanAnchorIndices(len(ips), prebuiltAnchorIPs)
		for _, j := range sniAnchors {
			if stopped || hasPassingAutoScanResult(results) {
				break
			}
			pairs := make([]autoScanProbePair, 0, len(ips))
			for _, ip := range ips {
				pairs = append(pairs, pairFor(ip, snis[j]))
			}
			run(pairs, pickFirst)
		}
		for _, i := range ipAnchors {
			if stopped || hasPassingAutoScanResult(results) {
				break
			}
			pairs := make([]autoScanProbePair, 0, len(snis))
			for _, sni := range snis {
				pairs = append(pairs, pairFor(ips[i], sni))
			}
			run(pairs, pickFirst)
		}
		if !stopped && hasPassingAutoScanResult(results) {
			if pickFirst {
				stopped = true
			} else {
				anchorSweep()
			}
		}
	}
	if !stopped && !hasPassingAutoScanResult(results) {
		if retry := retryableAutoScanPairs(results); len(retry) > 0 {
			if emit != nil {
				emit("info", fmt.Sprintf("SNI auto-scan: retrying %d transient probe failure(s)", len(retry)))
			}
			for _, p := range retry {
				delete(probed, autoScanPairKey(p.IP, p.SNI))
			}
			run(retry, pickFirst)
			if !stopped && hasPassingAutoScanResult(results) {
				if pickFirst {
					stopped = true
				} else {
					anchorSweep()
				}
			}
		}
	}
	return results, timedOut, cancelled, busy, aborted
}

// scanPrebuiltAutoScan performs the complete pre-built list scan. The
// caller must already have checked sniAutoScanPrebuiltPending(settings).
// It scans every pre-built IP/SNI through scanPrebuiltCandidates (no
// 32-entry cap and no per-entry truncation), appends every passing entry
// with AutoAdded=true and pins the fastest passing pair.
// aborted=true means the owning Connect was invalidated; busy/cancel and
// scan failures are reported in the outcome.
func (a *App) scanPrebuiltAutoScan(parent context.Context, trigger string, emit func(level, msg string), abortedCheck func() bool) (prebuiltScanOutcome, bool) {
	var out prebuiltScanOutcome
	ips := cleanPrebuiltIPs(sniPrebuiltIPs())
	snis := cleanPrebuiltSNIs(sniPrebuiltSNIs())
	if len(ips) == 0 || len(snis) == 0 {
		emit("warn", "SNI auto-scan: no pre-built IP/SNI candidates to probe; keeping the current selection")
		return out, false
	}

	scanCtx, cancel := context.WithTimeout(parent, sniPrebuiltAutoScanBudget)
	defer cancel()
	pickFirst := sniAutoScanPickFirst(a.store.GetSettings())

	emit("info", fmt.Sprintf("SNI auto-scan: scanning %d pre-built IP(s) and %d pre-built SNI(s) (%s)",
		len(ips), len(snis), trigger))

	results, timedOut, cancelled, busy, aborted := a.scanPrebuiltCandidates(scanCtx, ips, snis, pickFirst, nil, emit, abortedCheck, "pre-built pair(s)")
	out.Probed = len(results)
	out.Passed = countAutoScanPassed(results)
	out.TimedOut = timedOut
	if aborted {
		return out, true
	}
	if cancelled || busy {
		out.Cancelled = cancelled
		out.Busy = busy
		return out, false
	}
	best, hasBest := pickBestAutoScanPair(results)
	out.Best, out.HasBest = best, hasBest
	if len(results) == 0 {
		return out, false
	}
	applied, addedIPs, addedSNIs, err := a.persistPrebuiltAutoScanResults(results, best, hasBest, ips, snis)
	out.Applied = applied
	out.AddedIPs = addedIPs
	out.AddedSNIs = addedSNIs
	out.Err = err
	return out, false
}

// Anchor discovery counts for a pool whose diagonal produced no passing
// pair: a handful of spread-out SNIs are tested against every IP, then a
// couple of spread-out IPs against every SNI.
const (
	prebuiltAnchorSNIs = 3
	prebuiltAnchorIPs  = 2
)

// autoScanAnchorIndices returns up to want indices spread evenly across
// [0, n) including 0, so anchor discovery samples the whole pool instead
// of only its (possibly dead) head.
func autoScanAnchorIndices(n, want int) []int {
	if n <= 0 || want <= 0 {
		return nil
	}
	if want > n {
		want = n
	}
	seen := make(map[int]bool, want)
	out := make([]int, 0, want)
	for k := 0; k < want; k++ {
		idx := 0
		if want > 1 {
			idx = k * (n - 1) / (want - 1)
		}
		if seen[idx] {
			continue
		}
		seen[idx] = true
		out = append(out, idx)
	}
	return out
}

// autoScanPoolFallbackOutcome reports what one cross-pool fallback found.
type autoScanPoolFallbackOutcome struct {
	Results   []autoScanPairResult
	Best      autoScanPairResult
	HasBest   bool
	TimedOut  bool
	Cancelled bool
	Busy      bool
	Aborted   bool
}

func mergeAutoScanIPs(groups ...[]string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, g := range groups {
		for _, raw := range g {
			ip := strings.TrimSpace(raw)
			if ip == "" || seen[ip] {
				continue
			}
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}

func mergeAutoScanSNIs(groups ...[]string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, g := range groups {
		for _, raw := range g {
			host := normalizeFakeSNI(raw)
			if host == "" || seen[host] {
				continue
			}
			seen[host] = true
			out = append(out, host)
		}
	}
	return out
}

// autoScanFallbackPools is the exhaustive cross-pool reliability fallback
// for when the checked pool found no working pair. It first retries the
// transient failures from prior once, then scans the union of every
// selected checked IP/SNI, the resolved candidate dimensions and the
// complete pre-built lists (skipping pairs already attempted). It never
// adds or removes list entries: persisting the winning pair as a loose pin
// still pushes it to the front of the engine's endpoint/SNI pools.
func (a *App) autoScanFallbackPools(parent context.Context, settings Settings, candidateIPs, candidateSNIs []string, prior []autoScanPairResult, pickFirst bool, emit func(level, msg string), abortedCheck func() bool) autoScanPoolFallbackOutcome {
	var out autoScanPoolFallbackOutcome
	ctx, cancel := context.WithTimeout(parent, sniAutoScanFallbackBudget)
	defer cancel()
	skip := autoScanResultKeys(prior)

	if retry := retryableAutoScanPairs(prior); len(retry) > 0 {
		if emit != nil {
			emit("info", fmt.Sprintf("SNI auto-scan: retrying %d transient probe failure(s)", len(retry)))
		}
		res, err := a.runSNIAutoScanProbePairsMode(ctx, retry, pickFirst)
		if abortedCheck != nil && abortedCheck() {
			out.Aborted = true
			out.Results = append(out.Results, res...)
			return out
		}
		out.Results = append(out.Results, res...)
		out.Best, out.HasBest = pickBestAutoScanPair(out.Results)
		switch {
		case errors.Is(err, errSNIAutoScanBusy):
			out.Busy = true
			return out
		case errors.Is(err, context.Canceled):
			out.Cancelled = true
			return out
		case errors.Is(err, context.DeadlineExceeded):
			out.TimedOut = true
			return out
		}
		if out.HasBest {
			return out
		}
	}

	ips := mergeAutoScanIPs(candidateIPs, autoScanCheckedIPsCap(settings.SNIIPs, 0), cleanPrebuiltIPs(sniPrebuiltIPs()))
	snis := mergeAutoScanSNIs(candidateSNIs, autoScanCheckedSNIsCap(settings.SNISNIs, 0), cleanPrebuiltSNIs(sniPrebuiltSNIs()))
	if len(ips) == 0 || len(snis) == 0 {
		return out
	}
	if emit != nil {
		emit("info", fmt.Sprintf("SNI auto-scan: widening to %d IP(s) x %d SNI(s) across checked and pre-built pools", len(ips), len(snis)))
	}
	res, timedOut, cancelled, busy, aborted := a.scanPrebuiltCandidates(ctx, ips, snis, pickFirst, skip, emit, abortedCheck, "fallback pair(s)")
	out.Results = append(out.Results, res...)
	out.TimedOut = out.TimedOut || timedOut
	out.Cancelled = cancelled
	out.Busy = busy
	out.Aborted = aborted
	out.Best, out.HasBest = pickBestAutoScanPair(out.Results)
	return out
}

// persistPrebuiltAutoScanResults appends every passing pre-built IP/SNI
// that is not already in the live lists (AutoAdded=true, checked, stamped
// from its winning probe), stamps any matching existing rows, and pins the
// winning pair when it is still selectable. It runs under the store lock so
// a concurrent tab edit cannot be lost or duplicated.
func (a *App) persistPrebuiltAutoScanResults(results []autoScanPairResult, best autoScanPairResult, hasBest bool, candidateIPs, candidateSNIs []string) (bool, int, int, error) {
	byIP := make(map[string]SNIPairResult, len(results))
	bySNI := make(map[string]SNIPairResult, len(results))
	for _, r := range results {
		keepBestSNIResult(byIP, strings.TrimSpace(r.Result.IP), r.Result)
		keepBestSNIResult(bySNI, normalizeFakeSNI(r.Result.SNI), r.Result)
	}
	now := time.Now().Format(time.RFC3339)
	applied := false
	addedIPs, addedSNIs := 0, 0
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
		presentIP := make(map[string]bool, len(s.SNIIPs)+len(candidateIPs))
		for _, e := range s.SNIIPs {
			presentIP[strings.TrimSpace(e.IP)] = true
		}
		for _, raw := range candidateIPs {
			ip := strings.TrimSpace(raw)
			if ip == "" || presentIP[ip] {
				continue
			}
			r, ok := byIP[ip]
			if !ok || !r.OK {
				continue
			}
			presentIP[ip] = true
			entry := SNIIP{IP: ip, Source: "auto-scan", Selected: selTrue(), AutoAdded: true}
			stampSpoofIPResult(&entry, r, now)
			s.SNIIPs = append(s.SNIIPs, entry)
			addedIPs++
		}
		presentSNI := make(map[string]bool, len(s.SNISNIs)+len(candidateSNIs))
		for _, e := range s.SNISNIs {
			presentSNI[normalizeFakeSNI(e.Host)] = true
		}
		for _, raw := range candidateSNIs {
			host := normalizeFakeSNI(raw)
			if host == "" || presentSNI[host] {
				continue
			}
			r, ok := bySNI[host]
			if !ok || !r.OK {
				continue
			}
			presentSNI[host] = true
			entry := SNISNI{Host: host, Source: "auto-scan", Selected: selTrue(), AutoAdded: true}
			stampSpoofSNIResult(&entry, r, now)
			s.SNISNIs = append(s.SNISNIs, entry)
			addedSNIs++
		}
		if hasBest && autoScanPairStillSelectable(s, best.Result.IP, best.Result.SNI) {
			s.SNISelectedIP = best.Result.IP
			s.SNISelectedSNI = best.Result.SNI
			applied = true
		}
	})
	if err != nil {
		return false, 0, 0, err
	}
	return applied, addedIPs, addedSNIs, nil
}

// autoScanPrebuiltOnConnect runs the both-lists-empty pre-built scan
// inside the connect epoch's cancel hook. Like the checked-entry flow,
// only Connect invalidation (Disconnect / Reconnect / shutdown) aborts
// the connect; a scan failure, cancel or timeout keeps prior pins and
// lets the connect continue.
func (a *App) autoScanPrebuiltOnConnect(_ *Profile, settings Settings, epoch uint64) error {
	_ = settings
	ctx, release, ok := a.beginConnectAutoScan(epoch)
	if !ok {
		return errConnectAborted
	}
	defer release()
	emit := func(level, msg string) { a.emitLog("spoof", level, msg) }
	out, aborted := a.scanPrebuiltAutoScan(ctx, "connect", emit, func() bool {
		return ctx.Err() != nil || !a.connectCurrent(epoch)
	})
	if aborted {
		return errConnectAborted
	}
	if out.Busy {
		emit("warn", "SNI auto-scan skipped: a scan is already running")
		return nil
	}
	if out.Cancelled {
		emit("info", "SNI auto-scan cancelled; keeping the current selection")
		a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, out.Probed, out.Passed, "cancelled")
		return nil
	}
	if out.Err != nil {
		emit("error", fmt.Sprintf("SNI auto-scan: save results failed: %v", out.Err))
		a.recordSNIAutoScanHistory("connect", out.Best, false, out.Probed, out.Passed, fmt.Sprintf("save results failed: %v", out.Err))
		return nil
	}
	if !out.HasBest {
		if out.TimedOut {
			emit("warn", fmt.Sprintf("SNI auto-scan timed out after %d probe(s); no working pair, keeping the current selection", out.Probed))
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, out.Probed, out.Passed, "timed out; no working pair")
		} else {
			emit("warn", fmt.Sprintf("SNI auto-scan: %d pair(s) probed, none passed; keeping the current selection", out.Probed))
			a.recordSNIAutoScanHistory("connect", autoScanPairResult{}, false, out.Probed, out.Passed, "no passing pair")
		}
		return nil
	}
	if out.Applied {
		emit("info", fmt.Sprintf("SNI auto-scan selected %s / %s (%d ms; %d/%d probes passed; added %d IP(s), %d SNI(s) from the pre-built list)",
			out.Best.Result.IP, out.Best.Result.SNI, out.Best.Result.LatencyMs, out.Passed, out.Probed, out.AddedIPs, out.AddedSNIs))
		a.recordSNIAutoScanHistory("connect", out.Best, true, out.Probed, out.Passed, "")
	} else {
		emit("warn", fmt.Sprintf("SNI auto-scan best %s / %s changed during the scan; keeping the current selection",
			out.Best.Result.IP, out.Best.Result.SNI))
		a.recordSNIAutoScanHistory("connect", out.Best, false, out.Probed, out.Passed, "selection changed during scan")
	}
	return nil
}

// autoScanPrebuiltAfterFailedPing mirrors autoScanAfterFailedPing for the
// both-lists-empty state: scan the complete pre-built list, append passing
// entries and pin the fastest passing pair.
func (a *App) autoScanPrebuiltAfterFailedPing(startedIP, startedSNI string) (autoScanPairResult, bool) {
	emit := func(level, msg string) { a.emitLog("spoof", level, msg) }
	emit("info", fmt.Sprintf("SNI auto-scan: ping %s / %s failed; scanning the pre-built IP/SNI lists",
		strings.TrimSpace(startedIP), normalizeFakeSNI(startedSNI)))
	out, _ := a.scanPrebuiltAutoScan(context.Background(), "ping", emit, nil)
	if out.Busy {
		emit("warn", "SNI auto-scan skipped after failed ping: a scan is already running")
		return autoScanPairResult{}, false
	}
	if out.Cancelled {
		emit("info", "SNI auto-scan cancelled after failed ping; keeping the current selection")
		a.recordSNIAutoScanHistory("ping", autoScanPairResult{}, false, out.Probed, out.Passed, "cancelled")
		return autoScanPairResult{}, false
	}
	if out.Err != nil {
		emit("error", fmt.Sprintf("SNI auto-scan: save results failed: %v", out.Err))
		a.recordSNIAutoScanHistory("ping", out.Best, false, out.Probed, out.Passed, fmt.Sprintf("save results failed: %v", out.Err))
		return autoScanPairResult{}, false
	}
	if !out.HasBest {
		msg := fmt.Sprintf("SNI auto-scan after failed ping: %d pair(s) probed, none passed; keeping the current selection", out.Probed)
		errText := "no passing pair"
		if out.TimedOut {
			msg = fmt.Sprintf("SNI auto-scan after failed ping timed out after %d probe(s); no working pair, keeping the current selection", out.Probed)
			errText = "timed out; no working pair"
		}
		emit("warn", msg)
		a.recordSNIAutoScanHistory("ping", autoScanPairResult{}, false, out.Probed, out.Passed, errText)
		return autoScanPairResult{}, false
	}
	if !out.Applied {
		emit("warn", fmt.Sprintf("SNI auto-scan best %s / %s changed during the ping fallback scan; keeping the current selection",
			out.Best.Result.IP, out.Best.Result.SNI))
		a.recordSNIAutoScanHistory("ping", out.Best, false, out.Probed, out.Passed, "selection changed during scan")
		return autoScanPairResult{}, false
	}
	emit("info", fmt.Sprintf("SNI auto-scan selected %s / %s (%d ms; added %d IP(s), %d SNI(s) from the pre-built list) after failed ping",
		out.Best.Result.IP, out.Best.Result.SNI, out.Best.Result.LatencyMs, out.AddedIPs, out.AddedSNIs))
	a.recordSNIAutoScanHistory("ping", out.Best, true, out.Probed, out.Passed, "")
	return out.Best, true
}

// sniSchedulerRunPrebuilt is the scheduled counterpart of the both-empty
// pre-built list scan; it records history under the scheduler trigger and
// logs to the spoof source like the checked-list scheduler path.
func (a *App) sniSchedulerRunPrebuilt(trigger string, emit func(level, msg string)) {
	out, _ := a.scanPrebuiltAutoScan(context.Background(), trigger, emit, nil)
	if out.Busy {
		emit("warn", fmt.Sprintf("scheduled SNI scan (%s) skipped: a scan is already running", trigger))
		return
	}
	if out.Cancelled {
		emit("info", fmt.Sprintf("scheduled SNI scan (%s) cancelled; keeping the current selection", trigger))
		a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, out.Probed, out.Passed, "cancelled")
		return
	}
	if out.Err != nil {
		emit("error", fmt.Sprintf("scheduled SNI scan (%s): save results failed: %v", trigger, out.Err))
		a.recordSNIAutoScanHistory(trigger, out.Best, false, out.Probed, out.Passed, fmt.Sprintf("save results failed: %v", out.Err))
		return
	}
	if !out.HasBest {
		if out.TimedOut {
			emit("warn", fmt.Sprintf("scheduled SNI scan (%s) timed out after %d probe(s); no working pair, keeping the current selection", trigger, out.Probed))
			a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, out.Probed, out.Passed, "timed out; no working pair")
		} else {
			emit("warn", fmt.Sprintf("scheduled SNI scan (%s): %d pair(s) probed, none passed; keeping the current selection", trigger, out.Probed))
			a.recordSNIAutoScanHistory(trigger, autoScanPairResult{}, false, out.Probed, out.Passed, "no passing pair")
		}
		return
	}
	if out.Applied {
		emit("info", fmt.Sprintf("scheduled SNI scan (%s) selected %s / %s (%d ms; %d/%d probes passed; added %d IP(s), %d SNI(s) from the pre-built list)",
			trigger, out.Best.Result.IP, out.Best.Result.SNI, out.Best.Result.LatencyMs, out.Passed, out.Probed, out.AddedIPs, out.AddedSNIs))
		a.recordSNIAutoScanHistory(trigger, out.Best, true, out.Probed, out.Passed, "")
	} else {
		emit("warn", fmt.Sprintf("scheduled SNI scan (%s) best %s / %s changed during the scan; keeping the current selection",
			trigger, out.Best.Result.IP, out.Best.Result.SNI))
		a.recordSNIAutoScanHistory(trigger, out.Best, false, out.Probed, out.Passed, "selection changed during scan")
	}
}
