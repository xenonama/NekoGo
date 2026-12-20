package main

// chain_exit_map.go — per-leg exit map for the live connection
// (feature 16). Each leg is one reachable local proxy listener in the
// chain: the tunnel/exit-chain listener(s) the core or engines publish
// and the final local proxy port the rest of the machine dials. Every
// leg is probed through its own SOCKS listener for its exit IP, ASN,
// organisation and country, plus latency and packet loss over [attempts]
// probes.

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ChainExitLeg is one layer's measured exit.
type ChainExitLeg struct {
	Key         string  `json:"key"`
	Label       string  `json:"label"`
	Kind        string  `json:"kind"` // tunnel | exit-chain | final
	Port        int     `json:"port"`
	ExitIP      string  `json:"exitIp,omitempty"`
	ASN         string  `json:"asn,omitempty"`
	Org         string  `json:"org,omitempty"`
	Country     string  `json:"country,omitempty"`
	CountryName string  `json:"countryName,omitempty"`
	LatencyMs   int     `json:"latencyMs"`
	LossPct     float64 `json:"lossPct"`
	Attempts    int     `json:"attempts"`
	Successes   int     `json:"successes"`
	Error       string  `json:"error,omitempty"`
	CheckedAt   string  `json:"checkedAt"`
}

// ChainExitMap is the complete probe answer for the current connection.
type ChainExitMap struct {
	Running   bool           `json:"running"`
	Driver    string         `json:"driver,omitempty"`
	Legs      []ChainExitLeg `json:"legs"`
	CheckedAt string         `json:"checkedAt"`
}

const (
	chainExitProbeHost = "ipinfo.io"
	chainExitTimeout   = 8 * time.Second
)

// Test seam: swapped in tests to avoid network calls.
var chainExitProbeHook func(port, attempts int) ChainExitLeg

// ChainExitMap probes every live leg of the connection and returns the
// per-leg exit map. [attempts] defaults to 3 (range 1..10).
func (a *App) ChainExitMap(attempts int) (*ChainExitMap, error) {
	if attempts < 1 {
		attempts = 3
	}
	if attempts > 10 {
		attempts = 10
	}
	out := &ChainExitMap{CheckedAt: time.Now().Format(time.RFC3339)}
	legs := a.chainExitLegs()
	out.Legs = legs
	out.Running = len(legs) > 0
	if a.cores != nil {
		_, out.Driver, _ = a.cores.ChainRun()
	}
	if len(legs) == 0 {
		return out, nil
	}
	var wg sync.WaitGroup
	for i := range out.Legs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			port := out.Legs[i].Port
			var res ChainExitLeg
			if chainExitProbeHook != nil {
				res = chainExitProbeHook(port, attempts)
			} else {
				res = probeChainExitLeg(port, attempts)
			}
			res.Key = out.Legs[i].Key
			res.Label = out.Legs[i].Label
			res.Kind = out.Legs[i].Kind
			res.Port = port
			out.Legs[i] = res
		}(i)
	}
	wg.Wait()
	return out, nil
}

// chainExitLegs collects the distinct live proxy listeners in chain
// order: tunnel/exit-chain listeners first, the local proxy port last.
func (a *App) chainExitLegs() []ChainExitLeg {
	if a == nil || a.cores == nil {
		return nil
	}
	_, _, running := a.cores.Status()
	if !running {
		return nil
	}
	var legs []ChainExitLeg
	seen := map[int]bool{}
	add := func(key, label, kind string, port int) {
		if port < 1 || port > 65535 || seen[port] {
			return
		}
		seen[port] = true
		legs = append(legs, ChainExitLeg{Key: key, Label: label, Kind: kind, Port: port})
	}
	settings := a.store.GetSettings()
	if a.aetherMgr != nil && a.aetherMgr.Running() {
		label := "Aether tunnel"
		active := a.store.GetProfileMust(settings.ActiveProfileID)
		if d := aetherChainDriver(settings); d != "" && aetherChainRuns(&active, settings) {
			label = "Aether tunnel → " + chainDriverLabel(d)
		}
		add("aether", label, "tunnel", a.aetherMgr.Port())
	}
	if a.spoofMgr != nil && a.spoofMgr.IsRunning() {
		add("spoof", "SNI-spoof tunnel", "tunnel", a.spoofMgr.GetListenPort())
	}
	if chain, driver, port := a.cores.ChainRun(); chain && port > 0 {
		add("chain", "Exit chain ("+chainDriverLabel(driver)+")", "exit-chain", port)
	}
	if ports := a.ActiveProxyPorts(); ports.SOCKS > 0 {
		add("final", "Final local proxy", "final", ports.SOCKS)
	}
	// If only the final leg exists, call it the tunnel leg as well so the
	// map still reads as a chain rather than an empty layer list.
	if len(legs) == 1 && legs[0].Kind == "final" {
		legs[0].Kind = "tunnel"
		legs[0].Label = "Tunnel exit (local proxy)"
	}
	return legs
}

// GetProfileMust is a tiny helper around GetProfile with a zero Profile
// when the id is missing.
func (c *ConfigStore) GetProfileMust(id string) Profile {
	p, ok := c.GetProfile(id)
	if !ok {
		return Profile{}
	}
	return p
}

func probeChainExitLeg(port, attempts int) ChainExitLeg {
	res := ChainExitLeg{Attempts: attempts, CheckedAt: time.Now().Format(time.RFC3339)}
	var totalLatency int64
	var lastErr string
	for i := 0; i < attempts; i++ {
		info, latency, err := probeChainSocksExit(port)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		res.Successes++
		totalLatency += latency.Milliseconds()
		if res.ExitIP == "" {
			res.ExitIP = info.IP
			res.Org = info.Org
			res.ASN, res.Org = splitASNOrg(info.Org)
			res.Country = info.Country
		}
	}
	if res.Successes > 0 {
		res.LatencyMs = int(totalLatency / int64(res.Successes))
		if res.LatencyMs < 1 {
			res.LatencyMs = 1
		}
	} else {
		res.Error = lastErr
		if res.Error == "" {
			res.Error = "all probes failed"
		}
	}
	res.LossPct = float64(attempts-res.Successes) / float64(attempts) * 100
	return res
}

type chainExitIPInfo struct {
	IP      string `json:"ip"`
	Org     string `json:"org"`
	Country string `json:"country"`
}

// splitASNOrg splits ipinfo's "AS13335 Cloudflare, Inc." into the ASN
// and the organisation name.
func splitASNOrg(org string) (asn, name string) {
	org = strings.TrimSpace(org)
	if org == "" {
		return "", ""
	}
	first, rest, has := strings.Cut(org, " ")
	if strings.HasPrefix(strings.ToUpper(first), "AS") && len(first) > 2 {
		asn = strings.ToUpper(first)
		if has {
			name = strings.TrimSpace(rest)
		}
		return asn, name
	}
	return "", org
}

// probeChainSocksExit runs one HTTPS request through the SOCKS5 listener
// at 127.0.0.1:[port] and reads ipinfo's JSON exit description.
func probeChainSocksExit(port int) (chainExitIPInfo, time.Duration, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), chainExitTimeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", chainExitProbeHost)
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = fmt.Errorf("no IPv4 address for %s", chainExitProbeHost)
		}
		return chainExitIPInfo{}, 0, fmt.Errorf("resolve %s: %w", chainExitProbeHost, err)
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return chainExitIPInfo{}, 0, fmt.Errorf("dial socks 127.0.0.1:%d: %w", port, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(chainExitTimeout))
	if err := socksConnect(conn, ips[0].String(), 443); err != nil {
		return chainExitIPInfo{}, 0, err
	}
	tc := tls.Client(conn, &tls.Config{ServerName: chainExitProbeHost, MinVersion: tls.VersionTLS12})
	if err := tc.HandshakeContext(ctx); err != nil {
		return chainExitIPInfo{}, 0, fmt.Errorf("tls: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+chainExitProbeHost+"/json", nil)
	if err != nil {
		return chainExitIPInfo{}, 0, err
	}
	req.Header.Set("User-Agent", "NekoGo")
	req.Header.Set("Accept", "application/json")
	if err := req.Write(tc); err != nil {
		return chainExitIPInfo{}, 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), req)
	if err != nil {
		return chainExitIPInfo{}, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return chainExitIPInfo{}, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return chainExitIPInfo{}, 0, fmt.Errorf("exit lookup status %d", resp.StatusCode)
	}
	var info chainExitIPInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return chainExitIPInfo{}, 0, fmt.Errorf("exit lookup JSON: %w", err)
	}
	if info.IP == "" {
		return chainExitIPInfo{}, 0, fmt.Errorf("exit lookup returned no IP")
	}
	return info, time.Since(started), nil
}
