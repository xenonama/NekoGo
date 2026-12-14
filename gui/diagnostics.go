package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// DiagnosticsExport is the result of one diagnostics bundle write.
type DiagnosticsExport struct {
	Path  string `json:"path"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
	Logs  int    `json:"logs"`
}

// diagProfile is the shareable view of a profile: routing facts only,
// never credentials, raw JSON or the subscription token in its URL.
type diagProfile struct {
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	Core       string `json:"core"`
	Address    string `json:"address,omitempty"`
	Port       int    `json:"port,omitempty"`
	Network    string `json:"network,omitempty"`
	TLS        bool   `json:"tls,omitempty"`
	Reality    bool   `json:"reality,omitempty"`
	Group      string `json:"group,omitempty"`
	SourceHost string `json:"sourceHost,omitempty"`
	RawJSON    bool   `json:"rawOutbound,omitempty"`
}

// diagSubscription carries the feed identity, not the token-bearing URL.
type diagSubscription struct {
	Name      string `json:"name,omitempty"`
	Host      string `json:"host"`
	Enabled   bool   `json:"enabled"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

var (
	diagUUIDRe     = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	diagURLUserRe  = regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`)
	diagSecretKVRe = regexp.MustCompile(`(?i)\b(password|passwd|token|secret|uuid|auth|apikey|api_key|key)=([^&\s"']+)`)
	// Rendered configs and some engine banners use JSON or `key: value`,
	// not the query-string `key=value` shape above. Redact the value of
	// the same names in both the `"name": "value"` and `name: value`
	// forms without swallowing the surrounding punctuation.
	diagSecretJSONRe = regexp.MustCompile(`(?i)("(?:password|passwd|token|secret|uuid|auth|apikey|api_key|key|private_key|psk)"[ \t]*:[ \t]*")[^"]*(")`)
	diagSecretYAMLRe = regexp.MustCompile(`(?im)^([ \t]*(?:password|passwd|token|secret|uuid|auth|apikey|api_key|key|private_key|psk)[ \t]*:[ \t]*)(\S.*)$`)
	diagBearerRe     = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/-]+=*`)
)

// redactText scrubs the common secret shapes from log lines and paths
// before they enter a bundle the user may publish in an issue.
func redactText(s string) string {
	s = diagUUIDRe.ReplaceAllString(s, "<uuid>")
	s = diagURLUserRe.ReplaceAllString(s, "${1}<credentials>@")
	s = diagSecretKVRe.ReplaceAllString(s, "$1=<redacted>")
	s = diagSecretJSONRe.ReplaceAllString(s, "${1}<redacted>${2}")
	s = diagSecretYAMLRe.ReplaceAllString(s, "${1}<redacted>")
	s = diagBearerRe.ReplaceAllString(s, "${1}<redacted>")
	return redactPath(s)
}

// redactPath removes the Windows user name from absolute paths.
func redactPath(p string) string {
	if p == "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		p = strings.ReplaceAll(p, home, "%USERPROFILE%")
	}
	if appdata := os.Getenv("APPDATA"); appdata != "" {
		p = strings.ReplaceAll(p, appdata, "%APPDATA%")
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		p = strings.ReplaceAll(p, local, "%LOCALAPPDATA%")
	}
	return p
}

// diagHost keeps only the host of a subscription URL: the user and path
// can carry a per-account token that must never leave the machine.
func diagHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return raw
}

// lastErrorLog returns the most recent error-level line in the ring. A
// Connect failure is usually logged there before any tray/status path
// calls noteError, so this is the "last connection error" for the bundle.
func (a *App) lastErrorLog() string {
	logs := a.RecentLogs(0)
	for i := len(logs) - 1; i >= 0; i-- {
		if logs[i].Level == "error" {
			return logs[i].Message
		}
	}
	return ""
}

// cachedCoreVersion reads a version cache without spawning the binary.
// The About card has usually filled these already; a cold diagnostics
// export must not block for six engine probes.
func cachedCoreVersion(c *versionCache) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

func (a *App) diagnosticsBundle() ([]byte, []byte, int) {
	s := a.store.GetSettings()
	profiles := a.store.ListProfiles()
	now := time.Now().Format(time.RFC3339)

	bundle := map[string]any{
		"generatedAt": now,
		"app": map[string]any{
			"version":  appVersionValue(),
			"os":       runtime.GOOS,
			"arch":     runtime.GOARCH,
			"go":       runtime.Version(),
			"exe":      redactPath(executablePath()),
			"config":   redactPath(a.store.Dir()),
			"elevated": guiElevatedString(),
			"osBuild":  diagOSVersion(),
			"webView2": diagWebView2Version(),
		},
		"versions": map[string]string{
			"nekogoCore": cachedCoreVersion(&a.coreVer),
			"singBox":    cachedCoreVersion(&a.upstreamVer),
			"xray":       cachedCoreVersion(&a.xrayVer),
			"mihomo":     cachedCoreVersion(&a.mihomoVer),
			"aether":     cachedCoreVersion(&a.aetherVer),
			"tor":        cachedCoreVersion(&a.torVer),
		},
		"settings": map[string]any{
			"theme":            s.Theme,
			"language":         s.Language,
			"coreEngine":       s.CoreEngine,
			"mixedPort":        s.MixedPort,
			"inboundAddress":   s.InboundAddress,
			"tunEnabled":       s.TunEnabled,
			"tunStack":         s.TunStack,
			"systemProxy":      s.SystemProxy,
			"logLevel":         s.LogLevel,
			"advancedMode":     s.AdvancedMode,
			"autoConnect":      s.AutoConnect,
			"closeToTray":      s.CloseToTray,
			"startOnBoot":      s.StartOnBoot,
			"geoIPAutoDetect":  s.GeoIPAutoDetect,
			"corePath":         redactPath(s.CorePath),
			"upstreamCorePath": redactPath(s.UpstreamCorePath),
			"xrayPath":         redactPath(s.XrayPath),
			"mihomoPath":       redactPath(s.MihomoPath),
			"aetherPath":       redactPath(s.AetherPath),
			"torPath":          redactPath(s.TorPath),
			"logOutputPath":    redactPath(s.LogOutputPath),
			"subscriptions":    diagSubscriptions(s.Subscriptions),
		},
		"profiles": diagProfiles(profiles),
		"counts": map[string]int{
			"profiles":      len(profiles),
			"subscriptions": len(s.Subscriptions),
			"proxyGroups":   len(s.ProxyGroups),
		},
		"lastError":    redactText(a.LastError()),
		"lastErrorLog": redactText(a.lastErrorLog()),
	}
	if state, exists, err := readConfigState(a.store.statePath); err == nil && exists {
		bundle["state"] = map[string]int{
			"profiles": len(state.Profiles),
			"sniIps":   len(state.SNIIPs),
			"sniSnis":  len(state.SNISNIs),
		}
	}

	data, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		data = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
	}

	logs := a.RecentLogs(1000)
	var lb strings.Builder
	for _, e := range logs {
		fmt.Fprintf(&lb, "%s [%s/%s] %s\n", e.Time, e.Source, e.Level, redactText(e.Message))
	}
	return data, []byte(lb.String()), len(logs)
}

func (a *App) diagnosticsSummary(s Settings, profiles []Profile, logs int, now string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "NekoGo diagnostics\n")
	fmt.Fprintf(&b, "Generated: %s\n", now)
	fmt.Fprintf(&b, "Version: %s\n", appVersionValue())
	fmt.Fprintf(&b, "OS: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "Go: %s\n", runtime.Version())
	fmt.Fprintf(&b, "Executable: %s\n", redactPath(executablePath()))
	fmt.Fprintf(&b, "Config folder: %s\n", redactPath(a.store.Dir()))
	fmt.Fprintf(&b, "Elevated: %s\n", guiElevatedString())
	fmt.Fprintf(&b, "OS build: %s\n", diagOSVersion())
	fmt.Fprintf(&b, "WebView2: %s\n", diagWebView2Version())
	fmt.Fprintf(&b, "\nCores (cached version lines)\n")
	for _, row := range []struct{ name, version string }{
		{"nekogo_core", cachedCoreVersion(&a.coreVer)},
		{"sing-box", cachedCoreVersion(&a.upstreamVer)},
		{"xray", cachedCoreVersion(&a.xrayVer)},
		{"mihomo", cachedCoreVersion(&a.mihomoVer)},
		{"aether", cachedCoreVersion(&a.aetherVer)},
		{"tor", cachedCoreVersion(&a.torVer)},
	} {
		version := row.version
		if version == "" {
			version = "not queried this session"
		}
		fmt.Fprintf(&b, "  %-14s %s\n", row.name, version)
	}
	fmt.Fprintf(&b, "\nSettings\n")
	fmt.Fprintf(&b, "  theme=%s language=%s engine=%s mixedPort=%d\n", s.Theme, s.Language, s.CoreEngine, s.MixedPort)
	fmt.Fprintf(&b, "  tun=%v stack=%s systemProxy=%v advanced=%v\n", s.TunEnabled, s.TunStack, s.SystemProxy, s.AdvancedMode)
	fmt.Fprintf(&b, "  subscriptions=%d proxyGroups=%d profiles=%d\n", len(s.Subscriptions), len(s.ProxyGroups), len(profiles))
	for _, sub := range diagSubscriptions(s.Subscriptions) {
		fmt.Fprintf(&b, "  feed: %s (%s)\n", sub.Host, sub.Name)
	}
	if last := redactText(a.LastError()); last != "" {
		fmt.Fprintf(&b, "\nLast error\n  %s\n", last)
	} else if last := redactText(a.lastErrorLog()); last != "" {
		fmt.Fprintf(&b, "\nLast error (most recent error log line)\n  %s\n", last)
	}
	fmt.Fprintf(&b, "\nLog lines: %d (see logs.txt)\n", logs)
	return []byte(b.String())
}

func diagProfiles(profiles []Profile) []diagProfile {
	out := make([]diagProfile, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, diagProfile{
			Name:       p.Name,
			Protocol:   p.Protocol,
			Core:       p.Core.String(),
			Address:    p.Address,
			Port:       p.Port,
			Network:    p.Network,
			TLS:        p.TLS,
			Reality:    p.RealityEnabled,
			Group:      p.Group,
			SourceHost: diagHost(p.SubURL),
			RawJSON:    strings.TrimSpace(p.RawOutbound) != "",
		})
	}
	return out
}

func diagSubscriptions(subs []Subscription) []diagSubscription {
	out := make([]diagSubscription, 0, len(subs))
	for _, s := range subs {
		out = append(out, diagSubscription{
			Name:      s.Name,
			Host:      diagHost(s.URL),
			Enabled:   s.IsEnabled(),
			UpdatedAt: s.UpdatedAt,
		})
	}
	return out
}

// ExportDiagnostics writes one zip with a readable summary, redacted
// machine-readable facts and the recent log ring, then returns its path.
// The bundle intentionally contains no credentials, raw outbound JSON or
// subscription URL tokens, so it can be attached to a public issue.
func (a *App) ExportDiagnostics() (DiagnosticsExport, error) {
	dir := filepath.Join(a.store.Dir(), "diagnostics")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return DiagnosticsExport{}, fmt.Errorf("create diagnostics folder: %w", err)
	}
	path := filepath.Join(dir, "nekogo-diagnostics-"+time.Now().Format("20060102-150405")+".zip")
	// 0o600: the bundle is meant to be shared deliberately, not to be
	// readable by every account on the machine before the user sends it.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return DiagnosticsExport{}, fmt.Errorf("create diagnostics zip: %w", err)
	}
	zw := zip.NewWriter(f)
	files := 0
	write := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		files++
		return nil
	}
	jsonData, logs, logCount := a.diagnosticsBundle()
	if err := write("diagnostics.json", jsonData); err != nil {
		_ = zw.Close()
		_ = f.Close()
		return DiagnosticsExport{}, err
	}
	if err := write("summary.txt", a.diagnosticsSummary(a.store.GetSettings(), a.store.ListProfiles(), logCount, time.Now().Format(time.RFC3339))); err != nil {
		_ = zw.Close()
		_ = f.Close()
		return DiagnosticsExport{}, err
	}
	if err := write("logs.txt", logs); err != nil {
		_ = zw.Close()
		_ = f.Close()
		return DiagnosticsExport{}, err
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		return DiagnosticsExport{}, err
	}
	if err := f.Close(); err != nil {
		return DiagnosticsExport{}, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return DiagnosticsExport{}, err
	}
	a.emitLog("gui", "info", "Diagnostics exported to "+path)
	return DiagnosticsExport{Path: path, Files: files, Bytes: st.Size(), Logs: logCount}, nil
}

// RevealPath opens a file in Explorer (selecting it) or its folder on
// other platforms. Only paths inside the config folder are accepted: the
// binding must never become a generic "launch any path" primitive.
func (a *App) RevealPath(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("no path")
	}
	dir := a.store.Dir()
	abs, err := filepath.Abs(raw)
	if err != nil {
		return err
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("path is outside the config folder")
	}
	if _, err := os.Stat(abs); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return exec.Command("explorer", "/select,"+abs).Start()
	}
	return openURLFallback(filepath.Dir(abs))
}

func executablePath() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return ""
}

func guiElevatedString() string {
	if runtime.GOOS != "windows" {
		return "n/a"
	}
	elevated, err := guiElevated()
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	if elevated {
		return "yes"
	}
	return "no"
}
