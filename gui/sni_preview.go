package main

// sni_preview.go — SNI routing dry-run ("Preview" button).
//
// SpoofPreview resolves exactly the target Start would dial, renders the
// same engine config and argv, and returns them without writing a file or
// spawning the engine. The inspectable payload therefore stays in sync
// with Start's real invocation while having no side effects.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// SpoofPreview is the read-only description of one prospective SNI-spoof
// launch. ConfigJSON is sanitized by construction: it only carries the
// engine pools and SNIConfig knobs, never profile credentials.
type SpoofPreview struct {
	ProfileID    string         `json:"profileId"`
	ProfileName  string         `json:"profileName"`
	Protocol     string         `json:"protocol"`
	Exe          string         `json:"exe"`
	Argv         []string       `json:"argv"`
	ConfigPath   string         `json:"configPath"`
	ConfigJSON   string         `json:"configJson"`
	Config       map[string]any `json:"config"`
	ListenHost   string         `json:"listenHost"`
	ListenPort   int            `json:"listenPort"`
	EndpointIP   string         `json:"endpointIp"`
	EndpointPort int            `json:"endpointPort"`
	FakeSNI      string         `json:"fakeSni"`
	Route        string         `json:"route"`
	Warnings     []string       `json:"warnings,omitempty"`
}

// SpoofPreview renders the exact target, config and argv Start would use
// for profileID, without writing the config file or starting anything.
func (a *App) SpoofPreview(profileID string) (SpoofPreview, error) {
	var out SpoofPreview
	if a == nil || a.store == nil {
		return out, fmt.Errorf("config store not ready")
	}
	p, ok := a.store.GetProfile(profileID)
	if !ok {
		return out, fmt.Errorf("profile %q not found", profileID)
	}
	if !p.Core.IsSpoof() {
		return out, fmt.Errorf("profile %q is not a CoreSpoof profile (got %s)", p.Name, p.Core.String())
	}
	if p.Protocol != "trojan" && p.Protocol != "vless" {
		return out, fmt.Errorf("sni-spoof needs a trojan or vless profile (got %q)", p.Protocol)
	}
	if strings.TrimSpace(p.Address) == "" {
		return out, fmt.Errorf("sni-spoof needs a profile address (domain or loopback)")
	}
	settings := a.store.GetSettings()
	endpointIP, fakeSNI, endpointPort, err := resolveSNITarget(&p, settings)
	if err != nil {
		return out, err
	}
	m := a.spoofMgr
	if m == nil {
		m = &SpoofManager{}
	}
	exe, err := m.resolveSpoofExe()
	if err != nil {
		return out, err
	}
	port, err := freePort()
	if err != nil {
		return out, fmt.Errorf("pick spoof listen port: %w", err)
	}
	cfgJSON, err := buildSpoofConfigJSON(&p, settings, port, endpointIP, endpointPort, fakeSNI)
	if err != nil {
		return out, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(cfgJSON, &cfg); err != nil {
		return out, fmt.Errorf("decode generated spoof config: %w", err)
	}
	cfgPath := filepath.Join(spoofExeDir(exe), fmt.Sprintf("spoof-config-%d.json", port))
	argv := []string{exe, "run", "-c", cfgPath}
	remoteAddr := strings.TrimSpace(p.Address)
	if port := p.Port; port >= 1 && port <= 65535 {
		remoteAddr = fmt.Sprintf("%s:%d", remoteAddr, port)
	}
	out = SpoofPreview{
		ProfileID:    p.ID,
		ProfileName:  p.Name,
		Protocol:     p.Protocol,
		Exe:          exe,
		Argv:         argv,
		ConfigPath:   cfgPath,
		ConfigJSON:   string(cfgJSON),
		Config:       cfg,
		ListenHost:   "127.0.0.1",
		ListenPort:   port,
		EndpointIP:   endpointIP,
		EndpointPort: endpointPort,
		FakeSNI:      fakeSNI,
		Route: fmt.Sprintf("127.0.0.1:%d -> %s:%d (fake SNI %s) -> %s (%s over %s)",
			port, endpointIP, endpointPort, fakeSNI, remoteAddr, p.Protocol, p.Network),
		Warnings: []string{"Dry run only: nothing was written or started. Start picks a fresh listen port."},
	}
	if guiUnelevated() {
		out.Warnings = append(out.Warnings, "Starting the engine requires administrator rights.")
	}
	return out, nil
}
