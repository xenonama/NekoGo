package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// ProfileIssue is one preflight finding for a profile. Errors block a
// save/connect; warnings describe something that will probably not work
// but that the user is allowed to keep.
type ProfileIssue struct {
	Severity string `json:"severity"` // error | warning
	Field    string `json:"field,omitempty"`
	Message  string `json:"message"`
}

// ProfileValidation is the result of validating a profile without saving
// or connecting. OK is false when at least one issue is an error.
type ProfileValidation struct {
	OK     bool           `json:"ok"`
	Issues []ProfileIssue `json:"issues,omitempty"`
}

const (
	issueError   = "error"
	issueWarning = "warning"
)

// supportedVisionFlows is what the shipped Xray/sing-box builds accept.
// Legacy direct/origin flows were removed upstream, so a profile carrying
// one would start and then fail the handshake.
var supportedVisionFlows = map[string]bool{
	"xtls-rprx-vision":        true,
	"xtls-rprx-vision-udp443": true,
}

// ErrorText joins the error messages for callers that need one line.
func (v ProfileValidation) ErrorText() string {
	var parts []string
	for _, issue := range v.Issues {
		if issue.Severity == issueError {
			parts = append(parts, issue.Message)
		}
	}
	return strings.Join(parts, "; ")
}

// profileValidation checks everything a save or connect would reject plus
// the common mistakes the core only reports much later (missing
// credentials, REALITY on the spoof core, an unsupported transport).
// It performs no network or port work: the form and the import preview
// call it while the user types.
func profileValidation(p Profile) ProfileValidation {
	issues := make([]ProfileIssue, 0, 4)
	seen := make(map[string]bool, 4)
	add := func(severity, field, message string) {
		message = strings.TrimSpace(message)
		if message == "" {
			return
		}
		key := severity + "|" + field + "|" + message
		if seen[key] {
			return
		}
		seen[key] = true
		issues = append(issues, ProfileIssue{Severity: severity, Field: field, Message: message})
	}

	if strings.TrimSpace(p.Name) == "" {
		add(issueError, "name", "profile name is required")
	}
	if strings.TrimSpace(p.Address) == "" && strings.TrimSpace(p.RawOutbound) == "" && !aetherProfileNeedsNoAddress(&p) {
		add(issueError, "address", "address is required (or rawOutbound JSON)")
	}
	if err := validateProfileForSave(p); err != nil {
		add(issueError, "", err.Error())
	}
	if p.Protocol == "aether" && strings.TrimSpace(p.RawOutbound) == "" {
		normalized := p
		if err := normalizeAether(&normalized); err != nil {
			add(issueError, "aether", err.Error())
		}
	}
	if p.Core.IsSpoof() && strings.TrimSpace(p.RawOutbound) == "" {
		if err := spoofEligibilityIssue(&p); err != nil {
			add(issueError, "core", err.Error())
		}
	}

	// Credentials: these four protocols cannot dial without one. A raw
	// outbound carries its own, and Aether has its own settings.
	if strings.TrimSpace(p.RawOutbound) == "" && p.Protocol != "aether" {
		switch strings.ToLower(strings.TrimSpace(p.Protocol)) {
		case "vless", "vmess", "trojan", "shadowsocks":
			if strings.TrimSpace(p.IDOrPassword) == "" {
				add(issueError, "idOrPassword", fmt.Sprintf("%s needs an id/password", p.Protocol))
			}
		}
		if strings.EqualFold(strings.TrimSpace(p.Protocol), "shadowsocks") &&
			strings.TrimSpace(p.Method) == "" {
			add(issueWarning, "method", "shadowsocks usually needs a method (e.g. aes-256-gcm)")
		}
	}

	if p.RealityEnabled && !p.Core.IsSpoof() {
		if strings.TrimSpace(p.RealityPubKey) == "" {
			add(issueError, "realityPublicKey", "REALITY needs a public key")
		}
		if strings.TrimSpace(p.RealityShortID) == "" {
			add(issueWarning, "realityShortId", "REALITY usually needs a shortId")
		}
		if !p.TLS {
			add(issueWarning, "tls", "REALITY runs inside TLS; turn TLS on")
		}
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		if proto != "vless" && proto != "vmess" {
			add(issueWarning, "protocol", fmt.Sprintf("REALITY is a VLESS/VMess transport (got %q)", p.Protocol))
		}
	}
	if flow := strings.TrimSpace(p.Flow); flow != "" {
		if !strings.EqualFold(strings.TrimSpace(p.Protocol), "vless") {
			add(issueWarning, "flow", fmt.Sprintf("xtls flow only applies to VLESS (got %q)", p.Protocol))
		} else if !supportedVisionFlows[strings.ToLower(flow)] {
			add(issueError, "flow", fmt.Sprintf("xtls flow %q is not supported (use xtls-rprx-vision)", p.Flow))
		}
	}
	network := strings.ToLower(strings.TrimSpace(p.Network))
	if (network == "ws" || network == "xhttp" || network == "httpupgrade" || network == "grpc") && !p.TLS && !p.RealityEnabled {
		add(issueWarning, "tls", fmt.Sprintf("%s is usually carried inside TLS; turn TLS on if the server requires it", network))
	}
	if dialModeHasDecoy222(p.DialMode) {
		frag := strings.ToLower(strings.TrimSpace(p.TLSFragment))
		if (frag != "" && frag != "off") || strings.TrimSpace(p.FinalMask) != "" {
			add(issueWarning, "dialMode", "Decoy222 needs the ClientHello intact; disable TLS fragmentation/finalmask for this profile")
		}
	}
	ok := true
	for _, issue := range issues {
		if issue.Severity == issueError {
			ok = false
			break
		}
	}
	return ProfileValidation{OK: ok, Issues: issues}
}

// ValidateProfile is the frontend's preflight call: it reports exactly
// what SaveProfile/Connect would refuse, before either one runs, plus the
// local-port collisions that only make sense with the saved settings.
func (a *App) ValidateProfile(p Profile) ProfileValidation {
	validation := profileValidation(p)
	a.addPortConflicts(&validation, p)
	return validation
}

// addPortConflicts flags a loopback profile that dials a port NekoGo
// itself binds. That is not a remote port disagreement: connecting the
// profile sends traffic back into the local inbound, which loops until
// the probe times out. Static comparison only, so typing in the editor
// never opens a listener.
func (a *App) addPortConflicts(v *ProfileValidation, p Profile) {
	for _, issue := range portConflictIssues(p, a.store.GetSettings()) {
		v.Issues = append(v.Issues, issue)
		if issue.Severity == issueError {
			v.OK = false
		}
	}
}

// portConflictIssues is the settings-aware half of preflight: a loopback
// profile that dials a port NekoGo itself binds sends traffic back into
// the local inbound, which loops until the probe times out. Static
// comparison only, so typing in the editor never opens a listener.
func portConflictIssues(p Profile, s Settings) []ProfileIssue {
	if strings.TrimSpace(p.RawOutbound) != "" || p.Port <= 0 || !isLoopbackAddress(p.Address) {
		return nil
	}
	// The spoof engine relays this profile's TLS to remote:443, not to the
	// loopback port the link carried, so sharing the mixed port is harmless.
	if p.Core.IsSpoof() {
		return nil
	}
	var issues []ProfileIssue
	mixed := effectiveMixedPort(s.MixedPort)
	if p.Port == mixed || p.Port == mixed+1 {
		issues = append(issues, ProfileIssue{
			Severity: issueError,
			Field:    "port",
			Message: fmt.Sprintf("port %d is where NekoGo's local inbound listens; a profile dialing it loops back into the proxy (change the profile port or Mixed port)",
				p.Port),
		})
	}
	if s.TProxyPort > 0 && p.Port == s.TProxyPort {
		issues = append(issues, ProfileIssue{
			Severity: issueWarning,
			Field:    "port",
			Message:  fmt.Sprintf("port %d is also the TProxy inbound port", p.Port),
		})
	}
	if apiPort := hostPortNumber(s.XrayAPIAddress); apiPort > 0 && p.Port == apiPort {
		issues = append(issues, ProfileIssue{
			Severity: issueWarning,
			Field:    "port",
			Message:  fmt.Sprintf("port %d is also the Xray API port", p.Port),
		})
	}
	return issues
}

// hostPortNumber returns the port of "host:port", or 0 when the field is
// empty/not a host:port pair.
func hostPortNumber(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	_, port, err := net.SplitHostPort(raw)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}
