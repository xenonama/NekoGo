package main

// aether_masque_sni.go — the Aether multi-SNI list's per-name health
// check (feature 14). Profiles can hand aether.exe --masque-sni
// name1,name2,...; this probes each name the same way the SNI tab's
// "Ping & use" probes a decoy: resolve its A record over DoH and make a
// real TLS handshake against the address with that ServerName.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// AetherSNIHealth is one name's probe result.
type AetherSNIHealth struct {
	Name      string `json:"name"`
	OK        bool   `json:"ok"`
	IP        string `json:"ip,omitempty"`
	LatencyMs int    `json:"latencyMs"`
	TLS       string `json:"tls,omitempty"`
	Error     string `json:"error,omitempty"`
	ErrorKind string `json:"errorKind,omitempty"`
	CheckedAt string `json:"checkedAt"`
}

// Test seams: production resolves over DoH and handshakes TLS.
var (
	aetherSNIResolveHook = resolveA
	aetherSNIProbeHook   = probeOnePair
)

// aetherMasqueSNIListForHealth reads a profile's MasqueSNI value and
// falls back to the core default when it is blank.
func aetherMasqueSNIListForHealth(value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return []string{aetherMasqueSNI}, nil
	}
	return aetherMasqueSNINames(value)
}

// AetherMasqueSNIHealth probes every name in [value] (comma-separated,
// blank = the core default) and returns one result per name in order.
// A single name failure never fails the whole call; only an unreadable
// list returns an error.
func (a *App) AetherMasqueSNIHealth(value string) ([]AetherSNIHealth, error) {
	names, err := aetherMasqueSNIListForHealth(value)
	if err != nil {
		return nil, err
	}
	out := make([]AetherSNIHealth, len(names))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = probeAetherSNI(name)
		}(i, name)
	}
	wg.Wait()
	return out, nil
}

func probeAetherSNI(name string) AetherSNIHealth {
	res := AetherSNIHealth{Name: name, CheckedAt: time.Now().Format(time.RFC3339)}
	ctx, cancel := context.WithTimeout(context.Background(), 3*dohAttemptTimeout)
	defer cancel()
	ip, err := aetherSNIResolveHook(ctx, name)
	if err != nil {
		res.Error = err.Error()
		res.ErrorKind = "dns"
		return res
	}
	res.IP = ip
	pr := aetherSNIProbeHook(ctx, ip, name)
	res.OK = pr.OK
	res.LatencyMs = pr.LatencyMs
	res.TLS = pr.TLSVersion
	res.ErrorKind = pr.ErrorKind
	if !pr.OK {
		res.Error = pr.Error
		if res.Error == "" {
			res.Error = fmt.Sprintf("TLS handshake failed (%s)", pr.ErrorKind)
		}
	}
	return res
}
