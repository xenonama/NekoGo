package main

// sni_ping_use.go — the SNI tab's per-row "Ping & use" actions.
//
// Each list row can be pinged with a real TLS handshake and, when it
// passes, selected as the entry the engine actually uses:
//   - IP row: probe that IP against the pinned decoy SNI, then check it
//     and make it the primary IP (SNISelectedIP).
//   - SNI row: resolve the host's A record over DoH, probe the address it
//     returned, add/update that IP in the pool, check and pin it as the
//     primary IP, and check/pin the SNI as the primary decoy.
//
// The engine itself never resolves SNIs at connect time: these calls are
// the only path that turns a decoy name into an endpoint IP, and only on
// an explicit user click. A failed probe records the failure stamp and
// never selects the row; when Settings.SNIAutoScanOnConnect is enabled it
// then hands off to the auto scanner (autoScanAfterFailedPing), which
// probes the checked IP x decoy-SNI pool and pins the fastest working
// pair if one exists.

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// beginSNIScan reserves the single probe slot shared with ScanSNIPairs.
// A second probe while one is in flight fails fast instead of piling up.
// finish is idempotent: a handler releases the slot before handing off to
// the fallback auto scanner (which claims the same slot).
func beginSNIScan(total int) (context.Context, func(), error) {
	sniScanState.mu.Lock()
	if sniScanState.running {
		sniScanState.mu.Unlock()
		return nil, nil, fmt.Errorf("scan already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	sniScanState.running = true
	sniScanState.cancel = cancel
	sniScanState.done = 0
	sniScanState.total = total
	sniScanState.last = ""
	sniScanState.mu.Unlock()
	var once sync.Once
	finish := func() {
		once.Do(func() {
			cancel()
			sniScanState.mu.Lock()
			sniScanState.running = false
			sniScanState.cancel = nil
			sniScanState.mu.Unlock()
		})
	}
	return ctx, finish, nil
}

func pingUseIP4(raw string) (string, error) {
	v4 := net.ParseIP(strings.TrimSpace(raw)).To4()
	if v4 == nil {
		return "", fmt.Errorf("ping & use: %q is not an IPv4 address", raw)
	}
	return v4.String(), nil
}

func stampSpoofIPResult(e *SNIIP, r SNIPairResult, now string) {
	e.LastOK = r.OK
	e.LastMs = r.LatencyMs
	e.LastAt = now
	e.LastTLS = r.TLSVersion
	e.LastIssuer = r.CertIssuer
	e.LastSubject = r.CertSubject
	e.LastALPN = r.ALPN
	e.LastErrorKind = r.ErrorKind
}

func stampSpoofSNIResult(e *SNISNI, r SNIPairResult, now string) {
	e.LastOK = r.OK
	e.LastMs = r.LatencyMs
	e.LastAt = now
	e.LastTLS = r.TLSVersion
	e.LastIssuer = r.CertIssuer
	e.LastSubject = r.CertSubject
	e.LastALPN = r.ALPN
	e.LastErrorKind = r.ErrorKind
}

// SpoofPingAndUseIP probes one IP row against the pinned decoy SNI with a
// real TLS handshake. On success it stamps the row, checks it and makes
// it the primary IP (SNISelectedIP). On failure it only stamps the failed
// scan, leaving the current primary untouched.
func (a *App) SpoofPingAndUseIP(rawIP string) (SNIPairResult, error) {
	ip, err := pingUseIP4(rawIP)
	if err != nil {
		return SNIPairResult{IP: rawIP}, err
	}
	settings := a.store.GetSettings()
	sni := spoofPinSNI(&settings)
	res := SNIPairResult{IP: ip, SNI: sni}
	if sni == "" {
		return res, fmt.Errorf("ping & use: check a decoy SNI first — an IP probe needs a ServerName to present")
	}
	ctx, finish, err := beginSNIScan(1)
	if err != nil {
		return res, err
	}
	defer finish()
	res = probeOnePair(ctx, ip, sni)
	sniScanState.mu.Lock()
	sniScanState.done = 1
	sniScanState.last = ip + " / " + sni
	sniScanState.mu.Unlock()
	now := time.Now().Format(time.RFC3339)
	if err := a.store.UpdateSNI(func(s *Settings) {
		sel := true
		found := false
		for i := range s.SNIIPs {
			if strings.TrimSpace(s.SNIIPs[i].IP) != ip {
				continue
			}
			found = true
			stampSpoofIPResult(&s.SNIIPs[i], res, now)
			if res.OK {
				s.SNIIPs[i].Selected = &sel
			}
		}
		if !found {
			if res.OK {
				e := SNIIP{IP: ip, Source: "manual"}
				stampSpoofIPResult(&e, res, now)
				e.Selected = &sel
				s.SNIIPs = append(s.SNIIPs, e)
			}
		}
		// The probe tested this IP with the pinned SNI, so the SNI row
		// carries the same stamp (same contract as ScanSNIPairs).
		for i := range s.SNISNIs {
			if normalizeFakeSNI(s.SNISNIs[i].Host) == sni {
				stampSpoofSNIResult(&s.SNISNIs[i], res, now)
			}
		}
		if res.OK {
			s.SNISelectedIP = ip
		}
	}); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("SNI ping & use: save result failed: %v", err))
	}
	// Release the single-probe slot before the opt-in fallback scan: a
	// failed ping makes the auto scanner look for another checked SNI/IP,
	// or scan the complete pre-built lists when both lists are empty.
	finish()
	if !res.OK {
		a.autoScanAfterFailedPing(ip, sni)
	}
	return res, nil
}

// SpoofPingAndUseSNI resolves a decoy SNI over DoH, probes the returned
// address with a real TLS handshake and, when it passes, adds/updates
// that IP in the pool and makes it the primary endpoint together with
// the SNI. A resolve or handshake failure is reported on the row and
// never changes the current selection.
func (a *App) SpoofPingAndUseSNI(rawHost string) (SNIPairResult, error) {
	host := normalizeFakeSNI(rawHost)
	res := SNIPairResult{SNI: host}
	if host == "" {
		return res, fmt.Errorf("ping & use: empty decoy SNI")
	}
	ctx, finish, err := beginSNIScan(1)
	if err != nil {
		return res, err
	}
	defer finish()

	resolveCtx, cancel := context.WithTimeout(ctx, 3*dohAttemptTimeout)
	ip, rerr := resolveA(resolveCtx, host)
	cancel()
	if rerr != nil {
		now := time.Now().Format(time.RFC3339)
		res.Error = rerr.Error()
		res.ErrorKind = "dns"
		if uerr := a.store.UpdateSNI(func(s *Settings) {
			for i := range s.SNISNIs {
				if normalizeFakeSNI(s.SNISNIs[i].Host) == host {
					stampSpoofSNIResult(&s.SNISNIs[i], res, now)
				}
			}
		}); uerr != nil {
			a.emitLog("gui", "error", fmt.Sprintf("SNI ping & use: save result failed: %v", uerr))
		}
		finish()
		a.autoScanAfterFailedPing("", host)
		return res, fmt.Errorf("ping & use %s: resolve: %w", host, rerr)
	}
	res = probeOnePair(ctx, ip, host)
	sniScanState.mu.Lock()
	sniScanState.done = 1
	sniScanState.last = ip + " / " + host
	sniScanState.mu.Unlock()
	now := time.Now().Format(time.RFC3339)
	if err := a.store.UpdateSNI(func(s *Settings) {
		sel := true
		sniFound := false
		for i := range s.SNISNIs {
			if normalizeFakeSNI(s.SNISNIs[i].Host) != host {
				continue
			}
			sniFound = true
			stampSpoofSNIResult(&s.SNISNIs[i], res, now)
			if res.OK {
				s.SNISNIs[i].Selected = &sel
			}
		}
		if !sniFound {
			e := SNISNI{Host: host, Source: "manual"}
			stampSpoofSNIResult(&e, res, now)
			if res.OK {
				e.Selected = &sel
			}
			s.SNISNIs = append(s.SNISNIs, e)
		}
		ipFound := false
		for i := range s.SNIIPs {
			if strings.TrimSpace(s.SNIIPs[i].IP) != ip {
				continue
			}
			ipFound = true
			stampSpoofIPResult(&s.SNIIPs[i], res, now)
			if res.OK {
				s.SNIIPs[i].Selected = &sel
			}
		}
		if !ipFound && res.OK {
			// Only a passing address joins the pool; a failed handshake
			// must not clutter the list with an unusable entry.
			e := SNIIP{IP: ip, Source: "doh", Selected: &sel}
			stampSpoofIPResult(&e, res, now)
			s.SNIIPs = append(s.SNIIPs, e)
		}
		if res.OK {
			s.SNISelectedIP = ip
			s.SNISelectedSNI = host
		}
	}); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("SNI ping & use: save result failed: %v", err))
	}
	finish()
	if !res.OK {
		a.autoScanAfterFailedPing(ip, host)
	}
	return res, nil
}
