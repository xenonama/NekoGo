package main

import (
	"encoding/json"
	"time"
)

// CoreType selects which proxy engine runs a profile.
type CoreType int

const (
	// CoreSingBox runs the profile with nekogo_core (sing-box engine).
	CoreSingBox CoreType = iota
	// CoreXray runs the profile with xray.exe (Xray-core).
	CoreXray
	// CoreSpoof routes trojan/vless through the sni-spoof core:
	// sing-box transports raw TLS to sni-spoof.exe, which injects
	// fake ClientHello via WinDivert. MODE is always "SNI Only".
	CoreSpoof
	// CoreMihomo runs the profile with mihomo.exe (Clash Meta). The
	// profile renders as one mihomo proxy behind a single-member select
	// group matched by a MATCH rule, so every connection takes it;
	// stats, the connection table and latency probes read mihomo's own
	// external controller (the Clash REST API).
	CoreMihomo
)

// String returns a human readable core name.
func (c CoreType) String() string {
	switch c {
	case CoreXray:
		return "xray"
	case CoreSpoof:
		return "spoof"
	case CoreMihomo:
		return "mihomo"
	default:
		return "sing-box"
	}
}

// IsXray reports whether the core is Xray.
func (c CoreType) IsXray() bool { return c == CoreXray }

// IsSpoof reports whether the core is the SNI-spoof engine.
func (c CoreType) IsSpoof() bool { return c == CoreSpoof }

// IsMihomo reports whether the core is the mihomo (Clash Meta) engine.
func (c CoreType) IsMihomo() bool { return c == CoreMihomo }

// Profile is the GUI-side canonical profile format. It is deliberately a
// superset: sing-box profiles are translated to a sing-box outbound JSON
// snippet, Xray profiles are translated to an Xray config.json by
// xray_manager.go, and mihomo profiles to a Clash Meta document by
// mihomo_manager.go.
type Profile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Core     CoreType `json:"core"`
	Protocol string   `json:"protocol"` // vless, vmess, trojan, shadowsocks, ...

	// Server endpoint.
	Address string `json:"address"`
	Port    int    `json:"port"`

	// Credentials. Meaning depends on Protocol:
	// vless/vmess: UUID, trojan: password, shadowsocks: password, etc.
	IDOrPassword string `json:"idOrPassword,omitempty"`
	// Shadowsocks method, e.g. aes-256-gcm.
	Method string `json:"method,omitempty"`
	// VMess alterId (legacy) and security (auto/aes-128-gcm/...).
	AlterID  int    `json:"alterId,omitempty"`
	Security string `json:"security,omitempty"`

	// Transport / TLS.
	Network        string `json:"network,omitempty"` // tcp, ws, grpc, h2, kcp, quic, xhttp
	TLS            bool   `json:"tls,omitempty"`
	ServerName     string `json:"serverName,omitempty"`     // SNI
	Fingerprint    string `json:"fingerprint,omitempty"`    // uTLS fingerprint
	RealityEnabled bool   `json:"realityEnabled,omitempty"` // Xray REALITY
	RealityPubKey  string `json:"realityPublicKey,omitempty"`
	RealityShortID string `json:"realityShortId,omitempty"`
	RealitySpiderX string `json:"realitySpiderX,omitempty"`
	Flow           string `json:"flow,omitempty"` // xtls-rprx-vision, etc.
	Path           string `json:"path,omitempty"` // ws/h2/grpc path or serviceName
	Host           string `json:"host,omitempty"` // ws/h2 host header
	// XHTTP transport knobs carried by PattNG/Xray links: `mode=`
	// (auto/packet-up/stream-up/stream-one) and `extra=` (a raw JSON
	// object of server knobs, rendered verbatim into xhttpSettings).
	// Empty means the core default.
	XHTTPMode  string `json:"xhttpMode,omitempty"`
	XHTTPExtra string `json:"xhttpExtra,omitempty"`
	// TLS cipher list from `cs=` (colon-separated, e.g.
	// TLS_AES_256_GCM_SHA384:...). Rendered into Xray tlsSettings.
	CipherSuites  string `json:"cipherSuites,omitempty"`
	ALPN          string `json:"alpn,omitempty"`
	AllowInsecure bool   `json:"allowInsecure,omitempty"`
	// TLS fingerprint preset (chrome, firefox, safari, ios, android,
	// edge, randomized, or "none"). Takes precedence over the legacy
	// Fingerprint field; empty/"none" keeps legacy behavior.
	TLSFingerprint string `json:"tlsFingerprint,omitempty"`
	// TLS fragment mode: ""/"off" disables, "tlshello" fragments the
	// TLS hello, "1-3" fragments packets 1-3 (xray packets range).
	TLSFragment string `json:"tlsFragment,omitempty"`
	// Fragment length range, e.g. "10-20" (xray finalmask length).
	TLSFragmentLen string `json:"tlsFragmentLen,omitempty"`
	// Fragment interval in ms (xray finalmask delay upper bound).
	TLSFragmentInt int `json:"tlsFragmentInt,omitempty"`
	// Raw Xray finalmask JSON carried by PattNG-style `fm=` links. Xray
	// renders it verbatim; the sing-box builder falls back to its boolean
	// fragment flag (the mask has no sing-box equivalent). Empty when the
	// link carried no finalmask.
	FinalMask string `json:"finalMask,omitempty"`
	// Xray streamSettings.sockopt.dialMode carried by PattN links
	// (`dialMode=`, PattN by Patterniha). Rendered verbatim by the Xray
	// builder; Decoy222 requires patterniha/Xray-core. Empty when the
	// link carried none.
	DialMode string `json:"dialMode,omitempty"`
	// Mux (connection multiplexing): disabled when false. sing-box
	// renders a multiplex block, xray a mux block (concurrency).
	MuxEnabled bool `json:"muxEnabled,omitempty"`
	// Mux sub-protocol for sing-box: h2mux (default), smux, yamux.
	// Empty means the default; xray ignores it.
	MuxProtocol string `json:"muxProtocol,omitempty"`
	// Mux concurrency: xray mux concurrency and sing-box
	// max_connections. 0 means the core default (xray renders 8).
	MuxConcurrency int `json:"muxConcurrency,omitempty"`

	// For sing-box profiles this may carry a raw outbound JSON object that
	// is merged verbatim into the generated sing-box config. For Xray
	// profiles it may carry a raw Xray outbound JSON object.
	RawOutbound string `json:"rawOutbound,omitempty"`

	// Test URL override.
	TestURL string `json:"testUrl,omitempty"`

	// WireGuard (Protocol == "wireguard") typed settings. The endpoint
	// stays Server Address/Port above so endpoint pickers, latency tests
	// and share-link import keep working unchanged. Empty/zero values use
	// the native WireGuard defaults (172.16.0.2/32, MTU 1420,
	// keepalive 25); reserved is optional (WARP "0,0,0").
	WireGuardPrivateKey    string `json:"wireGuardPrivateKey,omitempty"`
	WireGuardPeerPublicKey string `json:"wireGuardPeerPublicKey,omitempty"`
	WireGuardAddress       string `json:"wireGuardAddress,omitempty"`
	WireGuardMTU           int    `json:"wireGuardMtu,omitempty"`
	WireGuardReserved      string `json:"wireGuardReserved,omitempty"`
	WireGuardKeepalive     int    `json:"wireGuardKeepalive,omitempty"`

	// Aether (PattNG port): the WARP tunnel engine settings, only used
	// when Protocol is "aether". One aether.exe process runs per
	// connect (see aether_manager.go); the main core dials its SOCKS
	// listener. Typed settings live in Aether, imported PattNG share
	// links carry the same fields (gui/aether.go).
	Aether aetherSettings `json:"aether,omitempty"`
	// AetherEnginePort pins the engine port a throwaway probe core dials.
	// A probe renders its config against its own temporary engine this
	// way instead of publishing (and later clearing) the process-wide
	// live port, so a Connect racing a probe can never have its port
	// replaced. Never persisted or exposed (json:"-").
	AetherEnginePort int `json:"-"`

	// SpoofEnginePort pins a throwaway probe's spoof listener without
	// publishing it to the live connection. Never persisted or exposed.
	SpoofEnginePort int `json:"-"`

	// Last measured latency in ms (0 = never tested).
	LastLatency int `json:"lastLatency,omitempty"`
	// When LastLatency was measured (nil = never tested). Pointer so
	// encoding/json omitempty actually omits the unset value (BUG-017):
	// a plain time.Time never omits and serialized as year-1.
	LastTestedAt *time.Time `json:"lastTestedAt,omitempty"`

	// GeoIP country detection (Stage 3): ISO-3166 alpha-2 uppercase
	// (e.g. "DE"), empty when unknown or the DB is missing.
	CountryCode string `json:"countryCode,omitempty"`
	// Localized English country name from the DB.
	CountryName string `json:"countryName,omitempty"`
	// When the lookup last ran (for staleness, nil = never).
	// Pointer for the same BUG-017 omitempty reason as LastTestedAt.
	CountryAt *time.Time `json:"countryAt,omitempty"`
	// Last measured-egress country probe attempt for profiles whose flag
	// cannot be derived from the dialled endpoint (Aether, SNI-spoofing).
	// Runtime state only (state.json); throttles background retries.
	CountryProbeAt *time.Time `json:"countryProbeAt,omitempty"`

	// Subscription group name (empty for manual profiles).
	Group string `json:"group,omitempty"`
	// Source subscription URL (empty for manual profiles or legacy
	// imports recorded before this field existed). Lets edits and
	// deletes match a feed's profiles precisely; the group name is the
	// fallback for legacy rows.
	SubURL string `json:"subUrl,omitempty"`
	// Last successful connect, RFC3339 (empty if never connected).
	LastConnectedAt string `json:"lastConnectedAt,omitempty"`
	// Successful connect count, used to rank the "most used" profile
	// windows shared by the tray menu and the Servers rail. Runtime state
	// only: config_state.go keeps it out of the durable profile payload.
	ConnectCount int `json:"connectCount,omitempty"`
}

// Stats is a core-agnostic traffic snapshot.
type Stats struct {
	Uplink   int64 `json:"uplink"`
	Downlink int64 `json:"downlink"`
	// Per-tag breakdown when the core provides it.
	UplinkByTag   map[string]int64 `json:"uplinkByTag,omitempty"`
	DownlinkByTag map[string]int64 `json:"downlinkByTag,omitempty"`
	Running       bool             `json:"running"`
	Core          string           `json:"core"`
	// ApiDown flags that the core process is alive but its stats API
	// is unreachable, so uplink/downlink are stale (not real zeros).
	ApiDown bool `json:"apiDown,omitempty"`
}

// TestResult is the outcome of a latency/connectivity probe.
type TestResult struct {
	OutboundTag string `json:"outboundTag"`
	LatencyMs   int32  `json:"latencyMs"`
	Error       string `json:"error,omitempty"`
}

// IPTestResult is one outbound's egress IP + country (Advanced Phase C).
// The core reports the ISO-2 code; Country is the English name filled
// best-effort from the local GeoIP DB (empty when unavailable).
type IPTestResult struct {
	OutboundTag string `json:"outboundTag,omitempty"`
	IP          string `json:"ip,omitempty"`
	Country     string `json:"country,omitempty"`
	CC          string `json:"cc,omitempty"`
	Error       string `json:"error,omitempty"`
}

// SpeedTestResult is a download/upload measurement (Advanced Phase C).
// Mbps fields parse the core's "12.34Mbps"/"5.67Kbps"/"1.23Gbps"
// strings; absent directions stay 0 and are omitted (xray measures
// download only).
type SpeedTestResult struct {
	DownloadMbps  float64 `json:"downloadMbps,omitempty"`
	UploadMbps    float64 `json:"uploadMbps,omitempty"`
	LatencyMs     int     `json:"latencyMs,omitempty"`
	ServerName    string  `json:"serverName,omitempty"`
	ServerCountry string  `json:"serverCountry,omitempty"`
	OutboundTag   string  `json:"outboundTag,omitempty"`
	Cancelled     bool    `json:"cancelled,omitempty"`
	Error         string  `json:"error,omitempty"`
}

// URLTestResult is a single URL probe through the active core.
type URLTestResult struct {
	URL       string `json:"url"`
	LatencyMs int    `json:"latencyMs"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

// LastNetworkResults bundles the last-known tool results without
// running anything: sing-box reporter reads (draining) or the xray
// manager's in-memory cache. Nil sections mean "no data yet".
type LastNetworkResults struct {
	IP           *IPTestResult     `json:"ip,omitempty"`
	Speed        *SpeedTestResult  `json:"speed,omitempty"`
	SpeedRunning bool              `json:"speedRunning"`
	URL          *URLTestResult    `json:"url,omitempty"`
	Country      []SpeedTestResult `json:"country,omitempty"`
}

// Connection describes one active proxied connection (sing-box only;
// Xray exposes no connection table via its API).
type Connection struct {
	ID       string `json:"id"`
	Outbound string `json:"outbound"`
	Network  string `json:"network"`
	Dest     string `json:"dest"`
	Protocol string `json:"protocol"`
	Domain   string `json:"domain"`
	Process  string `json:"process"`
	Upload   int64  `json:"upload"`
	Download int64  `json:"download"`
}

// ConnectionList is the ListConnections result. Truncated is true when
// the server capped the list at the newest 500 entries (P3-3).
type ConnectionList struct {
	Connections []Connection `json:"connections"`
	Truncated   bool         `json:"truncated"`
}

// Settings are global GUI settings persisted to config.json.
type Settings struct {
	Theme string `json:"theme"` // dark | light
	// ColoredText applies the high-contrast colored text palette
	// (Settings -> Appearance). Frontend toggles the <html> class.
	ColoredText bool `json:"coloredText"`
	MixedPort   int  `json:"mixedPort"` // HTTP inbound port (SOCKS listens on MixedPort+1)
	// InboundAddress is the listen address for local inbounds
	// ("127.0.0.1" default; "0.0.0.0" shares on the LAN). Empty
	// means loopback. Validated + normalized on save.
	InboundAddress string `json:"inboundAddress,omitempty"`
	// DnsRemote/DnsDirect are upstream DNS servers rendered into the
	// sing-box dns block (DoH URLs like https://8.8.8.8/dns-query,
	// plain IPs, or "local"). Empty (default) keeps the previous
	// system-DNS behavior: no dns block is rendered at all.
	DnsRemote string `json:"dnsRemote,omitempty"`
	DnsDirect string `json:"dnsDirect,omitempty"`
	// Global fragment (TLS hello fragmentation) override: when
	// FragmentEnabled, every mapped profile renders with these
	// fragment options instead of its own (raw-JSON profiles are
	// exempt — raw bypasses the builders). Applies on reconnect.
	FragmentEnabled bool `json:"fragmentEnabled,omitempty"`
	// Fragment mode: "tlshello" (default when empty) or an "N-M"
	// packets range.
	FragmentMode string `json:"fragmentMode,omitempty"`
	// Fragment length range, e.g. "10-20" (default when empty).
	FragmentLength string `json:"fragmentLength,omitempty"`
	// Fragment interval in ms (xray delay upper bound).
	FragmentInterval int `json:"fragmentInterval,omitempty"`
	// Global uTLS fingerprint override: when FingerprintEnabled,
	// every TLS-rendering profile uses FingerprintValue instead of
	// its own (raw-JSON profiles exempt). Applies on reconnect.
	FingerprintEnabled bool   `json:"fingerprintEnabled,omitempty"`
	FingerprintValue   string `json:"fingerprintValue,omitempty"`
	TProxyPort         int    `json:"tproxyPort"` // 0 = disabled
	TunEnabled         bool   `json:"tunEnabled"` // sing-box TUN
	// TunStack selects the sing-box TUN network stack.
	// system | gvisor | mixed; empty means the default (gvisor).
	// "gvisor" keeps TCP in the core and needs nothing from Windows.
	// "system" and "mixed" terminate TCP in the OS, which sees the
	// tunnel's own handshake as a new INBOUND connection to the core and
	// filters it unless the core is allowed through the firewall — then
	// DNS answers and TCP times out. They cost less CPU, so they stay
	// available, but they are not the default.
	TunStack string `json:"tunStack"`
	// TunOSStackMigrated is the one-time marker for the migration that
	// moved a stored "system"/"mixed" stack to the default. NekoGo
	// hardcoded that stack before the setting existed and persisted it on
	// its first save, so configs predate the fix rather than choosing it.
	// Once set, a deliberate pick of System/Mixed is never rewritten.
	TunOSStackMigrated bool `json:"tunOSStackMigrated,omitempty"`
	// The rest of the TUN group, after PattN's TunModeItem. Every field
	// is optional: an unset value renders what NekoGo rendered before the
	// field existed, so an upgrade never re-routes someone's traffic.
	// TunMTU is the interface MTU; 0 means tunMTU (1350). Raise it on a
	// clean link, lower it when a fragile one fragments.
	TunMTU int `json:"tunMTU,omitempty"`
	// TunAddress is the interface's IPv4 prefix; empty means tunAddress.
	TunAddress string `json:"tunAddress,omitempty"`
	// TunAddress6 is the interface's IPv6 prefix; empty means a PattN
	// pool entry, and it is only used when TunEnableIPv6 is on and the OS
	// will accept it (see tunTakesIPv6).
	TunAddress6 string `json:"tunAddress6,omitempty"`
	// TunEnableIPv6 puts an IPv6 prefix on the interface. Off by default,
	// unlike PattN: NekoGo has never given the TUN an IPv6 address, and
	// switching one on is a route change, not a setting cosmetic.
	TunEnableIPv6 bool `json:"tunEnableIPv6,omitempty"`
	// TunAutoRoute installs the default route into the TUN. Pointer so an
	// absent value keeps meaning "yes" (the historical hardcoded true)
	// rather than silently becoming a TUN that captures nothing.
	TunAutoRoute *bool `json:"tunAutoRoute,omitempty"`
	// TunStrictRoute blocks traffic that does not come from the TUN.
	// Plain bool: false is both PattN's NekoGo-compatible value and the
	// one NekoGo has always rendered.
	TunStrictRoute  bool     `json:"tunStrictRoute,omitempty"`
	TunRouteExclude []string `json:"tunRouteExclude,omitempty"`
	// TunIcmp is the ICMP policy: rule | direct | unreachable | drop |
	// reply. Empty means "rule", i.e. no ICMP rule rendered.
	TunIcmp         string `json:"tunIcmp,omitempty"`
	SystemProxy     bool   `json:"systemProxy"`     // remembered OS-proxy switch: Connect auto-ensures the OS proxy only when true (see ensureSystemProxy)
	ActiveProfileID string `json:"activeProfileId"` // last used profile
	XrayAPIAddress  string `json:"xrayApiAddress"`  // e.g. 127.0.0.1:10085
	SingBoxRPCAddr  string `json:"singboxRpcAddr"`  // e.g. 127.0.0.1 (port auto)
	CorePath        string `json:"corePath"`        // custom core override (nekogo_core.exe only)
	// UpstreamCorePath is the dedicated override for the OFFICIAL
	// sing-box CLI (sing-box.exe). It is never shared with CorePath: the
	// two engines are separate binaries and must never resolve to each
	// other's file.
	UpstreamCorePath string `json:"upstreamCorePath,omitempty"`
	XrayPath         string `json:"xrayPath"` // xray.exe override
	// MihomoPath is the dedicated override for mihomo.exe (Clash Meta).
	// Like UpstreamCorePath it is never shared with another engine's
	// override: the binaries are separate and must not resolve to each
	// other's file.
	MihomoPath string `json:"mihomoPath,omitempty"`
	// CoreEngine is the preferred core: custom (nekogo_core), upstream
	// (official sing-box), xray, or mihomo. Unsupported protocols fall back
	// to custom; raw outbound formats and SNI spoof keep their special routing.
	CoreEngine string `json:"coreEngine,omitempty"`
	AetherPath string `json:"aetherPath,omitempty"` // aether.exe override
	// TorPath is the standalone tor.exe override. It is separate from
	// AetherPath: aether carries Arti, which is not the Tor Project's
	// own daemon, and the two binaries must never resolve to each other.
	TorPath  string `json:"torPath,omitempty"`
	Language string `json:"language"` // en, zh, fa, ru...
	// PersianLeftToRight keeps the window left-to-right when Persian is
	// selected, so only the copy is translated. Nil means true; an
	// explicit false mirrors the whole interface to RTL.
	PersianLeftToRight *bool  `json:"persianLeftToRight,omitempty"`
	LogLevel           string `json:"logLevel"` // debug | info | warn | error (legacy "warning" migrates to "warn" on save)
	// ConsoleLogLimit is the newest number of buffered entries shown in the
	// Console. Nil keeps the legacy default; zero shows the whole buffer.
	ConsoleLogLimit *int `json:"consoleLogLimit,omitempty"`
	// LogOutputPath, when set, makes the GUI append every log line to
	// that file in addition to the in-memory buffer (Advanced Phase H).
	// Empty keeps the current in-memory-only behavior.
	LogOutputPath    string `json:"logOutputPath,omitempty"`
	StartMinimized   bool   `json:"startMinimized"`
	CloseToTray      bool   `json:"closeToTray"`
	AutoConnect      bool   `json:"autoConnect"`
	URLTestIntervalS int    `json:"urlTestIntervalS"`
	TestUrl          string `json:"testUrl,omitempty"` // latency probe URL override
	// Auto-detect profile countries on import/save (Stage 3).
	GeoIPAutoDetect bool `json:"geoIPAutoDetect"`
	// GeoLite2-Country.mmdb override (empty = auto-resolve).
	GeoIPDBPath string `json:"geoIPDBPath,omitempty"`
	// StartOnBoot launches NekoGo at login (Windows Run key,
	// applied by SetStartOnBoot; GetAutoRun reads the OS truth).
	StartOnBoot   bool `json:"startOnBoot"`
	Notifications bool `json:"notifications"`
	// TODO: WindowStyle has no visual effect yet (Wails window style is fixed).
	WindowStyle string `json:"windowStyle"` // rounded | square
	// SidebarLabels shows the text next to the sidebar icons. Pointer so
	// a config written before the toggle existed (key absent) keeps the
	// historical on default instead of reading as the zero-value false.
	SidebarLabels *bool `json:"sidebarLabels,omitempty"`
	// ShowConnectionTimer and ShowLiveTraffic gate the two optional
	// connection-card extras. Pointer so configs written before the
	// toggles existed keep the historical "on" default instead of
	// silently turning both displays off on upgrade.
	ShowConnectionTimer *bool          `json:"showConnectionTimer,omitempty"`
	ShowLiveTraffic     *bool          `json:"showLiveTraffic,omitempty"`
	Subscriptions       []Subscription `json:"subscriptions,omitempty"`
	// SubAutoUpdateM re-fetches every subscription every N minutes
	// (Throne parity: sub_auto_update). 0 (default) disables it.
	// Owned by the frontend scheduler; the backend stays on-demand.
	SubAutoUpdateM int `json:"subAutoUpdateM,omitempty"`
	// RawOverrideAck suppresses the Phase G one-time warning about
	// saving a raw config over per-section overrides. Plain bool
	// (not CoreOverrides) so it survives override resets.
	RawOverrideAck bool `json:"rawOverrideAck,omitempty"`
	// SpoofAutoDetectReverted marks the one-time revert of profiles
	// an older import auto-detect put on the spoof core (the detect
	// is now loopback-only, see import.go). Also set on fresh
	// installs so the revert window closes immediately; later
	// explicit conversions (SNI tab / profile form) are never
	// touched because the marker persists.
	SpoofAutoDetectReverted bool `json:"spoofAutoDetectReverted,omitempty"`
	AdvancedMode            bool `json:"advancedMode"`
	// CoreOverrides stores Advanced Mode Phase E per-section config
	// JSON, keyed by section name ("route", "dns", "inbound",
	// "experimental"). The managers merge the matching entry into the
	// rendered core config before writing it; absent keys render
	// defaults. Applies app-wide (per-profile overrides are out of
	// scope for Phase E).
	CoreOverrides map[string]json.RawMessage `json:"coreOverrides,omitempty"`
	// AdvancedLastTab remembers the last-visited Advanced panel tab
	// (Advanced Mode v2 hub). Empty = default ("overview").
	AdvancedLastTab string `json:"advancedLastTab,omitempty"`
	// CollapsedProxyGroups remembers which Proxies-tab remark groups
	// (subscription feeds) are collapsed, so a restart keeps the list
	// folded the way the user left it. Names are group labels; stale
	// entries for groups that no longer exist are harmless.
	CollapsedProxyGroups []string `json:"collapsedProxyGroups,omitempty"`
	// ProxyGroups lists user-created Proxies-tab remark groups. Feed groups
	// are implicit from Profile.Group; this keeps a manually named group in
	// the list before (or without) any profile being moved into it.
	ProxyGroups []string `json:"proxyGroups,omitempty"`
	// AdvancedPeekSimple shows the Simple shell while Advanced Mode
	// stays ON (peek mode). Reset when Advanced Mode is disabled.
	AdvancedPeekSimple bool `json:"advancedPeekSimple,omitempty"`
	// SpoofPsiphon chains Psiphon on top of a CoreSpoof connect: the
	// spoofed tunnel carries Psiphon's servers, traffic enters through
	// the TUN inbound and leaves through Psiphon. Only Connect runs the
	// chain (the SNI tab's standalone engine start never does).
	SpoofPsiphon bool `json:"spoofPsiphon,omitempty"`
	// SpoofTor is the same chain with Tor as the exit hop instead of
	// Psiphon: the spoofed tunnel carries Tor's relays, traffic enters
	// through the TUN inbound and leaves through a Tor circuit. One exit
	// chain per leg, so SaveSettings keeps whichever of the two switches
	// was already there and says which one it dropped.
	SpoofTor bool `json:"spoofTor,omitempty"`
	// SpoofXray runs a plain CoreSpoof connect on the Xray transport
	// instead of sing-box (nekogo_core). The spoof engine stays the
	// route; only the transport core changes. The SNI spoof + Psiphon
	// chain is exempt: its TUN inbound exists only on sing-box.
	SpoofXray bool `json:"spoofXray,omitempty"`
	// SpoofEnabled gates the SNI spoof engine at runtime. Absent means
	// enabled (configs predate the toggle); false makes CoreSpoof
	// profiles dial their own address with the normal transport instead
	// of through the engine — e.g. a local 127.0.0.1 tunnel the user
	// runs themselves.
	SpoofEnabled *bool `json:"spoofEnabled,omitempty"`
	// SNIAutoScanOnConnect enables the connect-time SNI auto scanner and
	// the failed-ping fallback scan. On a CoreSpoof connect it first pings
	// the checked entries the user configured — checked IPs against the
	// selected/fallback SNI, checked SNIs against the selected/fallback IP,
	// or both when both lists have checked entries. Only when that check
	// fails does it scan the checked IP and decoy-SNI matrix and pin the
	// fastest passing pair as the primary endpoint/SNI. When both lists are
	// empty and Auto-Scan is on, it instead scans NekoGo's complete
	// pre-built IP/SNI list once and appends every passing entry marked
	// AutoAdded (a yellow star beside the name). A failed manual
	// "Ping & use" row runs the same checked-matrix scan. Opt-in and
	// default off: B7 was an auto-scan the user could not disable. For
	// configured lists it never adds or removes entries, and when no pair
	// passes the existing selection stays in force.
	SNIAutoScanOnConnect bool `json:"sniAutoScanOnConnect,omitempty"`
	// SNIAutoScanStrategy selects how the auto scanner chooses the pair it
	// pins: "all" (or empty) probes every candidate and pins the fastest
	// passing pair; "first" stops as soon as the first pair passes.
	SNIAutoScanStrategy string `json:"sniAutoScanStrategy,omitempty"`
	// SNI auto-scan scheduler toggles, the Aether scan scheduler's SNI
	// counterpart: run the checked IP x SNI scan after startup, when the
	// local network changes, and once a day. Each run uses the one shared
	// scanner slot, stamps the checked rows, pins the fastest passing
	// pair and records SNIAutoScanHistory. Opt-in and default off.
	SNIAutoScanOnStartup       bool `json:"sniAutoScanOnStartup,omitempty"`
	SNIAutoScanOnNetworkChange bool `json:"sniAutoScanOnNetworkChange,omitempty"`
	SNIAutoScanDaily           bool `json:"sniAutoScanDaily,omitempty"`
	// SNIAutoScanHistory is the newest-first log of SNI auto-scan runs
	// (scheduled, connect, failed-ping and manual), capped in the backend
	// and carried over on save.
	SNIAutoScanHistory []SNIAutoScanHistoryEntry `json:"sniAutoScanHistory,omitempty"`
	// AetherPsiphon runs Psiphon on top of an Aether connect through the
	// Aether core's own chain mode: Psiphon's servers are dialled
	// through the tunnel, and the app keeps dialling the Psiphon
	// listener. A profile that names its own Psiphon mode keeps it.
	AetherPsiphon bool `json:"aetherPsiphon,omitempty"`
	// AetherTor runs Tor on top of an Aether connect through the core's
	// own chain mode: Tor's relays are dialled through the tunnel, and
	// the app keeps dialling the Tor listener. A profile that names its
	// own Tor mode keeps it.
	AetherTor bool `json:"aetherTor,omitempty"`
	// Chain Psiphon options (Settings → Chain, advanced mode). They
	// drive the two chain legs only — the SNI-spoof→Psiphon leg (a plain
	// psiphon-only aether run) and the Aether→Psiphon leg — and never a
	// profile's own tunnel: a profile with its own Aether Psiphon fields
	// keeps them. Empty means aether's own default.
	// ChainPsiphonRegion is the ISO alpha-2 egress country ("" = Psiphon
	// chooses).
	ChainPsiphonRegion string `json:"chainPsiphonRegion,omitempty"`
	// ChainPsiphonMode is the fronting shape: auto | cdn | direct.
	ChainPsiphonMode string `json:"chainPsiphonMode,omitempty"`
	// ChainPsiphonCDN/SNI/Sets carry the fronting overrides: own CDN
	// edge IPs, the SNI names used beside them, and the built-in edge
	// sets to try.
	ChainPsiphonCDN  string `json:"chainPsiphonCdnIps,omitempty"`
	ChainPsiphonSNI  string `json:"chainPsiphonCdnSni,omitempty"`
	ChainPsiphonSets string `json:"chainPsiphonCdnSets,omitempty"`
	// Chain Tor options (Settings → Chain, advanced mode), the Tor
	// sibling of the Psiphon ones above: they drive the two Tor chain
	// legs and never a profile's own tunnel.
	// ChainTorBridges is how the leg reaches the Tor network: auto tries
	// Tor plainly and turns to fetched bridges where it is blocked,
	// first goes to bridges at once, never uses none, own uses the lines
	// below.
	ChainTorBridges string `json:"chainTorBridges,omitempty"`
	// ChainTorRelays adds onionoo's running relays to the bridge pool:
	// auto (alongside bridgedb) | only | off. Consulted only while
	// bridges are fetched.
	ChainTorRelays string `json:"chainTorRelays,omitempty"`
	// ChainTorBridgeLines holds the user's own bridge lines, one per
	// line, in the shape a torrc uses. Read when ChainTorBridges is own.
	ChainTorBridgeLines string `json:"chainTorBridgeLines,omitempty"`
	// ReconnectMode is the Reconnect button: "off" hides it, "restart"
	// (the default, and what a config without the key meant) takes every
	// leg down and raises them again, "sticky" hands the SNI-spoof
	// chain's exit hop to the next connect instead of reaping it. See
	// reconnect.go.
	ReconnectMode string `json:"reconnectMode,omitempty"`
	// SNIConfig holds the sni-spoof engine options. Empty/zero values
	// mean "engine default" and are omitted from the generated
	// config JSON. Only used when a profile selects CoreSpoof.
	SNIConfig SNIConfig `json:"sniConfig,omitempty"`
	// SNISelectedIP/SNISelectedSNI are the endpoint and fake SNI used
	// for loopback (chained) profiles: the profile's own Address is
	// 127.0.0.1 and carries no usable endpoint of its own. While the
	// pinned entry stays checked in the SNI tab lists it wins; an
	// unchecked pin yields to the first checked entry (see spoofPinIP/
	// spoofPinSNI).
	SNISelectedIP  string `json:"sniSelectedIp,omitempty"`
	SNISelectedSNI string `json:"sniSelectedSni,omitempty"`
	// SNISelectionRev is the backend's monotonic revision for the pinned
	// pair above. Backend writers (auto scanner, ping & use, reset) bump
	// it whenever they change a pin. The frontend bumps it when the user
	// changes a pin in the SNI tab; SaveSettings carries the live pins
	// over when a posted snapshot has an older revision, so a stale
	// settings save cannot clobber a pin the scanner just chose.
	SNISelectionRev int64 `json:"sniSelectionRev,omitempty"`
	// SNIIPs/SNISNIs are the user-curated Cloudflare IP and decoy-SNI
	// lists shown in the SNI Spoofing tab. Scanner results persist
	// here (LastOK/LastMs/LastAt/LastTLS). For configured lists the
	// scanner never adds or removes entries; only the both-lists-empty
	// pre-built list auto-scan appends passing entries (AutoAdded, shown
	// with a yellow star). Selected (nil = active) marks the entries the
	// engine may use; unchecked entries stay in the list but are not
	// handed to the spoof pools.
	SNIIPs  []SNIIP  `json:"sniIps,omitempty"`
	SNISNIs []SNISNI `json:"sniSnis,omitempty"`
	// CloudflareScanResults is the shared ranked output of the
	// Cloudflare TLS scanner. It is consumed by the Tools tab, SNI
	// spoofing and profile endpoints, survives restarts, and is
	// rank-ordered by latency. Scanner APIs update it
	// atomically; SaveSettings carries the live list over.
	CloudflareScanResults []CloudflareScanResult `json:"cloudflareScanResults,omitempty"`
	// AetherScanResults are the endpoints the Aether tab found and
	// kept, newest-last. They survive tab switches and restarts; the
	// scan APIs update this list atomically.
	AetherScanResults []AetherScanResult `json:"aetherScanResults,omitempty"`
	// Aether scan scheduler flags: run a scan on startup, when the
	// network changes, and once a day; and when connecting an Aether
	// profile apply the best-ranked scan result first.
	AetherScanOnStartup       bool `json:"aetherScanOnStartup,omitempty"`
	AetherScanOnNetworkChange bool `json:"aetherScanOnNetworkChange,omitempty"`
	AetherScanDaily           bool `json:"aetherScanDaily,omitempty"`
	AetherApplyBestOnConnect  bool `json:"aetherApplyBestOnConnect,omitempty"`
	// AetherScanHistory is the newest-first log of scan runs (manual
	// and scheduled), capped in the backend and carried over on save.
	AetherScanHistory []AetherScanHistoryEntry `json:"aetherScanHistory,omitempty"`
	// AetherKeys are the WARP-key renewal knobs of the Aether tab. The
	// identities themselves live in TOML files beside the core, never in
	// config.json.
	AetherKeys aetherKeysSettings `json:"aetherKeys,omitempty"`
	// TorBridgeSources are extra HTTPS URLs the Tor bridge list refresh
	// reads plain bridge lines from (the built-in BridgeDB/Moat source is
	// always consulted). Each entry must be an https:// URL.
	TorBridgeSources []string `json:"torBridgeSources,omitempty"`
	// KillSwitch arms the fail-closed Windows Firewall/WFP block while
	// connected: outbound traffic is blocked at the OS for everything
	// except the tunnel engines, so an engine crash cannot leak.
	KillSwitch bool `json:"killSwitch,omitempty"`
	// PrivilegeSplit runs TUN/WinDivert privileged operations through the
	// elevated helper process over an authenticated pipe instead of
	// requiring the whole GUI to be elevated.
	PrivilegeSplit bool `json:"privilegeSplit,omitempty"`
	// MemoryTrimMinutes is how long the app stays minimized/in tray before
	// suspending pollers and trimming buffers; 0 disables automatic trim.
	MemoryTrimMinutes int `json:"memoryTrimMinutes,omitempty"`
}

// CloudflareScanResult is one passing endpoint found by the shared
// Cloudflare TLS scanner. Failures are discarded; LatencyMs is the full
// TCP+TLS handshake time and results are ranked by it ascending.
type CloudflareScanResult struct {
	IP          string `json:"ip"`
	SNI         string `json:"sni"`
	Port        int    `json:"port"`
	LatencyMs   int    `json:"latencyMs"`
	Family      string `json:"family,omitempty"` // ipv4 | ipv6
	TLSVersion  string `json:"tlsVersion,omitempty"`
	CertIssuer  string `json:"certIssuer,omitempty"`
	CertSubject string `json:"certSubject,omitempty"`
	ALPN        string `json:"alpn,omitempty"`
}

// CloudflareScanRequest configures one Cloudflare TLS scan. Zero values
// select the defaults: SNI www.cloudflare.com, ports [443], 2000 ms
// timeout, 8 sampled IPs per official range, both address families.
type CloudflareScanRequest struct {
	SNI             string `json:"sni,omitempty"`
	Ports           []int  `json:"ports,omitempty"`
	TimeoutMs       int    `json:"timeoutMs,omitempty"`
	SamplesPerRange int    `json:"samplesPerRange,omitempty"`
	IncludeIPv4     *bool  `json:"includeIPv4,omitempty"`
	IncludeIPv6     *bool  `json:"includeIPv6,omitempty"`
}

// CloudflareScanStatus is the live progress snapshot of the shared
// scanner.
type CloudflareScanStatus struct {
	Running   bool   `json:"running"`
	Done      int    `json:"done"`
	Total     int    `json:"total"`
	Last      string `json:"last,omitempty"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
}

// CloudflareApplyRequest names one scanner result to apply back into
// the SNI Spoofing lists atomically.
type CloudflareApplyRequest struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
	SNI  string `json:"sni,omitempty"`
}

// SNIConfig mirrors the sni-spoof engine tuning knobs
// (CORE_REPORT.md section 3). Every field is optional:
// empty/zero means "omit, let the engine default apply".
type SNIConfig struct {
	Method           string  `json:"method,omitempty"`
	Fingerprint      string  `json:"fingerprint,omitempty"`
	QUICMode         string  `json:"quicMode,omitempty"`
	IPMode           string  `json:"ipMode,omitempty"`
	HandshakeTimeout float64 `json:"handshakeTimeout,omitempty"`
	MaxConnections   int     `json:"maxConnections,omitempty"`
	FakeDelay        float64 `json:"fakeDelay,omitempty"`
	SeqOverlap       int     `json:"seqOverlap,omitempty"`
	PaddingSize      int     `json:"paddingSize,omitempty"`
}

// SNIIP is one Cloudflare endpoint candidate in the SNI tab list.
type SNIIP struct {
	IP            string `json:"ip"`
	Source        string `json:"source,omitempty"`
	LastOK        bool   `json:"lastOk,omitempty"`
	LastMs        int    `json:"lastMs,omitempty"`
	LastAt        string `json:"lastAt,omitempty"`
	LastTLS       string `json:"lastTls,omitempty"`
	LastIssuer    string `json:"lastIssuer,omitempty"`
	LastSubject   string `json:"lastSubject,omitempty"`
	LastALPN      string `json:"lastAlpn,omitempty"`
	LastErrorKind string `json:"lastErrorKind,omitempty"`
	Selected      *bool  `json:"selected,omitempty"`
	// AutoAdded marks an entry appended by the both-lists-empty
	// pre-built list auto-scan. The SNI tab renders a separate yellow
	// star beside the name; curated/manual entries leave it false.
	AutoAdded bool `json:"autoAdded,omitempty"`
}

// IsSelected reports whether the entry joins the active spoof pool.
// nil (legacy configs, fresh seeds) means active; the tab stores an
// explicit false when the user unchecks an entry.
func (e SNIIP) IsSelected() bool { return e.Selected == nil || *e.Selected }

// SNISNI is one decoy-SNI candidate in the SNI tab list.
type SNISNI struct {
	Host          string `json:"host"`
	Source        string `json:"source,omitempty"`
	LastOK        bool   `json:"lastOk,omitempty"`
	LastMs        int    `json:"lastMs,omitempty"`
	LastAt        string `json:"lastAt,omitempty"`
	LastTLS       string `json:"lastTls,omitempty"`
	LastIssuer    string `json:"lastIssuer,omitempty"`
	LastSubject   string `json:"lastSubject,omitempty"`
	LastALPN      string `json:"lastAlpn,omitempty"`
	LastErrorKind string `json:"lastErrorKind,omitempty"`
	Selected      *bool  `json:"selected,omitempty"`
	// AutoAdded marks an entry appended by the both-lists-empty
	// pre-built list auto-scan (see SNIIP.AutoAdded).
	AutoAdded bool `json:"autoAdded,omitempty"`
}

// IsSelected reports whether the entry joins the active spoof pool
// (see SNIIP.IsSelected).
func (e SNISNI) IsSelected() bool { return e.Selected == nil || *e.Selected }

// SpoofStats mirrors the sni-spoof [STATS] Snapshot line
// (CORE_REPORT.md section 5): scraped from stdout, no file, no RPC.
type SpoofStats struct {
	Active       uint64        `json:"active"`
	Total        uint64        `json:"total"`
	Success      uint64        `json:"success"`
	Failed       uint64        `json:"failed"`
	Uptime       float64       `json:"uptime"`
	SuccessRate  float64       `json:"success_rate"`
	BestEndpoint string        `json:"best_endpoint"`
	BestMethod   string        `json:"best_method"`
	Methods      []SpoofRanked `json:"methods"`
	UpBytes      uint64        `json:"up_bytes"`
	DownBytes    uint64        `json:"down_bytes"`
}

// SpoofRanked is one top-3 ranked bypass method entry.
type SpoofRanked struct {
	Key  string  `json:"key"`
	Ok   uint32  `json:"ok"`
	Fail uint32  `json:"fail"`
	Rate float64 `json:"rate"`
	// LatencyMs is the engine's EWMA time for this method; nil until the row
	// has been timed at all, which is why a 100% row can still look idle.
	LatencyMs *float64 `json:"latency_ms"`
	// Score is what auto ordered the rows on (success rate minus latency
	// drag) — without it the tab shows a rate and cannot explain the ranking.
	Score float64 `json:"score"`
}

// DefaultSettings returns sane first-run defaults.
// boolPtr returns a pointer to v, for Settings fields whose unset (nil)
// state must differ from an explicit false.
func boolPtr(v bool) *bool { return &v }

func intPtr(v int) *int { return &v }

const defaultConsoleLogLimit = 300

func DefaultSettings() Settings {
	return Settings{
		Theme:          "dark",
		ColoredText:    false,
		MixedPort:      2080,
		TunEnabled:     false,
		TunStack:       tunStackDefault,
		TunAutoRoute:   boolPtr(true),
		SystemProxy:    true,
		XrayAPIAddress: "127.0.0.1:10085",
		SingBoxRPCAddr: "127.0.0.1", // CPU audit #2: "info" emits a line per connection open/close;
		// "warn" keeps that churn off the default path. debug/info stay
		// valid values in config.json for troubleshooting.
		LogLevel:            defaultLogLevel,
		ConsoleLogLimit:     intPtr(defaultConsoleLogLimit),
		Language:            "en",
		PersianLeftToRight:  boolPtr(true),
		CloseToTray:         true,
		URLTestIntervalS:    300,
		TestUrl:             "https://www.gstatic.com/generate_204",
		GeoIPAutoDetect:     true,
		GeoIPDBPath:         "", // auto-resolve
		StartOnBoot:         false,
		Notifications:       true,
		WindowStyle:         "rounded",
		SidebarLabels:       boolPtr(true),
		ShowConnectionTimer: boolPtr(true),
		ShowLiveTraffic:     boolPtr(true),
		AdvancedMode:        false,
		SNIConfig:           SNIConfig{Method: "hello_split", Fingerprint: "legacy", QUICMode: "block", IPMode: "ipv4"},
		// The SNI Spoofing tab is curated-list driven: fresh installs
		// start with the TLS-verified Cloudflare IPs + decoy SNIs
		// (sni_defaults.go) and a working pin, so Start works before
		// any manual entry or scan.
		SNISelectedIP:  defaultSNISelectedIP,
		SNISelectedSNI: defaultSNISelectedSNI,
		SNIIPs:         DefaultSNIIPs(),
		SNISNIs:        DefaultSNISNIs(),
		CoreEngine:     "custom",
		// SNI spoofing defaults to enabled; the toggle turns the engine
		// off so SNI Spoofing profiles dial their own address.
		SpoofEnabled: boolPtr(true),
		// The connect-time auto scanner and its scheduler toggles are
		// opt-in (B7 was an auto-scan that could not be turned off).
		SNIAutoScanOnConnect:       false,
		SNIAutoScanOnStartup:       false,
		SNIAutoScanOnNetworkChange: false,
		SNIAutoScanDaily:           false,
		// The Reconnect button restarts every leg, which is what it did
		// before the mode existed; the chain handoff is opt-in.
		ReconnectMode:     reconnectRestart,
		MemoryTrimMinutes: 5,
	}
}

// LogEntry is one line forwarded from a core process to the log viewer.
type LogEntry struct {
	ID      uint64 `json:"id"`
	Level   string `json:"level"`
	Source  string `json:"source"` // sing-box | xray | gui
	Message string `json:"message"`
	Time    string `json:"time"`
	// Pinned marks connection summaries (Aether connect / SNI spoofing
	// connected) that stay visible regardless of the Console line limit,
	// buffer trims and Clear watermarks.
	Pinned bool `json:"pinned,omitempty"`
}

// CountryRefreshResult summarizes one RefreshAllCountries run.
type CountryRefreshResult struct {
	Updated int      `json:"updated"`
	Skipped int      `json:"skipped"`
	Failed  int      `json:"failed"`
	Errors  []string `json:"errors,omitempty"`
}

// GeoIPStatus reports DB availability + path for the UI.
type GeoIPStatus struct {
	Available bool   `json:"available"`
	Path      string `json:"path"`
	Error     string `json:"error,omitempty"`
}

// backupVersion is the only ExportAllData/ImportAllData format
// version (Advanced Mode Phase F).
const backupVersion = 1

// BackupBlob is the Phase F export document: whole Settings plus
// explicit profiles/subscriptions/overrides snapshots. Subscriptions
// and CoreOverrides duplicate Settings fields on purpose so an
// inspector sees them without digging into settings.
type BackupBlob struct {
	Version       int                        `json:"version"`
	ExportedAt    string                     `json:"exportedAt"`
	Settings      Settings                   `json:"settings"`
	Profiles      []Profile                  `json:"profiles"`
	Subscriptions []Subscription             `json:"subscriptions"`
	CoreOverrides map[string]json.RawMessage `json:"coreOverrides,omitempty"`
}
