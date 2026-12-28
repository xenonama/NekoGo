package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// appVersion is overridden at link time by build.bat. Unstamped development
// builds resolve the repository's VERSION file through appVersionValue.
var appVersion string

// App is the Wails bound service. Every public method is callable from the
// Vue frontend.
//
// NOTE (Part 6 P3-1): the following bound methods have no frontend
// callers today and are intentionally kept — Shutdown and
// ShouldHideOnClose serve main.go/tray logic, AttachWailsApp serves the
// Go runtime wiring (it takes a non-serializable *application.App and is
// Go-only in practice). The next audit should not flag them as dead.
type App struct {
	mu    sync.Mutex
	store *ConfigStore
	// updaterMu guards the last check, byte progress and durable notices.
	// The small updates.json cache is independent of the large config file.
	updaterOpMu         sync.Mutex
	updaterMu           sync.Mutex
	updaterLoaded       bool
	updaterRows         map[string]updaterRowState
	updaterBytes        map[string][2]int64
	updaterRunning      map[string]bool
	updaterProxyEnabled bool
	updaterContexts     map[string]context.Context
	updaterCancels      map[string]context.CancelFunc
	// forkReleaseCheck caches the NekoGo release for one CheckUpdates pass
	// so the nekogo and nekogo_core rows share a single GitHub request.
	forkReleaseCheck  *forkReleaseCheck
	updaterHTTPOnce   sync.Once
	updaterHTTPClient *http.Client
	cores             *CoreManager
	singbox           *SingBoxManager
	xray              *XrayManager
	// spoofMgr owns the sni-spoof.exe child process (CoreSpoof).
	// Wired into cores via SetSpoofManager; the SNI tab drives it
	// directly through the Spoof* bound methods below.
	spoofMgr *SpoofManager
	// aetherMgr owns the aether.exe engine for aether profiles.
	// Wired into cores via SetAetherManager: a connect on an aether
	// profile starts the engine first, then the main core dials its
	// SOCKS listener.
	aetherMgr *AetherManager
	// psiphonMgr owns the second aether.exe child of the SNI spoof →
	// Psiphon chain. Wired into cores via SetPsiphonManager: it is a
	// member of the CoreSpoof group and stops with it.
	psiphonMgr *AetherManager
	// torMgr owns the aether.exe child of the SNI spoof → Tor chain —
	// the same leg with the other exit chain, so the two managers are
	// never both running and a leg picks one (spoofChainDriver).
	torMgr *AetherManager
	// upstreamMgr owns the official sing-box.exe CLI child process when
	// Settings.CoreEngine == "upstream". Wired into cores via
	// SetUpstreamSingBoxManager.
	upstreamMgr *UpstreamSingBoxManager
	// mihomoMgr owns the mihomo.exe (Clash Meta) child process for
	// CoreMihomo profiles. Wired into cores via SetMihomoManager.
	mihomoMgr *MihomoManager
	tray      trayController
	// trayBuilder rebuilds the tray with identical menu+callbacks;
	// set by main.go, used when closeToTray flips false->true after
	// a launch that skipped tray creation. Nil in tests unless set.
	trayBuilder func() trayController
	logCh       chan LogEntry
	logBuf      []LogEntry
	logMu       sync.RWMutex
	logSeq      uint64
	quitting    bool
	wailsApp    *application.App
	// GeoIP country detector (Stage 3; degrades to empty when the DB
	// is missing — never blocks, never fails saves).
	geo *GeoIP
	// Cached "<exe> version" first lines for the About diagnostics card.
	// Each cache is keyed on the configured binary path (P3-15): a
	// Settings corePath change invalidates the stale value.
	coreVer     versionCache
	upstreamVer versionCache
	xrayVer     versionCache
	mihomoVer   versionCache
	aetherVer   versionCache
	torVer      versionCache
	// orphanScanDone is closed when the startup orphan scan finished.
	// The scan runs in the background (it spawns wmic + tasklist, ~420
	// ms measured) so the window appears immediately; Connect waits for
	// it so a stray core can never hold a port into the first Connect.
	orphanScanDone chan struct{}
	// lastErrMu guards lastErr: the most recent startup/tray-level
	// error (auto-connect, tray connect/disconnect). Empty when none.
	// Surfaced to the UI via LastError so a failed silent connect is
	// visible instead of looking like "no auto-connect configured".
	lastErrMu sync.Mutex
	lastErr   string
	// connMu guards connBusy/connEpoch: shared "a Connect is in flight"
	// state covering auto-connect and user/tray Connect alike
	// (integration BUG-001/002). The frontend polls it via Status and
	// IsConnectBusy. Disconnect invalidates this epoch as well as the
	// CoreManager epoch so a Connect still waiting to start cannot revive
	// after the user cancelled it.
	connMu    sync.Mutex
	connBusy  bool
	connID    string
	connEpoch uint64
	// connScanCancel cancels the current connect's optional SNI
	// auto-scan probe pool when Connect is invalidated (Disconnect /
	// Reconnect / shutdown). Nil when no connect-time scan is in flight.
	connScanCancel context.CancelFunc
	// coreApply blocks new public connects while an updater replaces a
	// core image. The updater's reconnect uses the internal connect path.
	coreApply bool
	// importMu guards importBusy: at most one link/subscription import
	// runs at a time. Each one builds its "already have this node" set
	// BEFORE the network fetch and SaveProfile matches by id only, so two
	// overlapping imports (a manual per-feed refresh does not set the
	// busy flag the auto-update timer checks, and two feeds from the same
	// reseller share nodes) both file the same node as new — a duplicate
	// that stays in Proxies forever.
	importMu   sync.Mutex
	importBusy bool
	// autoProxyOn tracks whether THIS session ensured the OS proxy in
	// Connect (GUI-owned, any core). Disconnect/Shutdown only revert
	// what we ensured — never a proxy the user turned on manually via
	// Console -> System. Guarded by connMu.
	autoProxyOn bool
	// sysProxyHook overrides SetSystemProxy/ClearSystemProxy in tests
	// with a fake that records enable/disable calls (nil in
	// production). Unexported so the Wails bindings surface is
	// unchanged.
	sysProxyHook func(enable bool) error
	// sysStateHook overrides the OS proxy state read in tests with a
	// fake reporting (enabled, server) (nil in production, which
	// reads the real OS switch). Lets ensureSystemProxy prove its
	// skip-vs-repair branches without touching the registry.
	// Unexported, no bindings change.
	sysStateHook func() (bool, string, error)
	// coreStarter overrides CoreManager.Start in tests (nil in
	// production): Connect exercises the full auto-proxy block without
	// spawning a real core process. Unexported, no bindings change.
	coreStarter func(p *Profile, s Settings) error
	// refreshMu guards refreshCancel: at most one RefreshAllCountries
	// runs at a time, and CancelRefreshCountries aborts it
	// (integration BUG-003). refreshDone/refreshTotal are progress
	// counters read by RefreshCountriesProgress (atomics: workers bump
	// them without holding refreshMu). refreshRun numbers the
	// registrations: Cancel frees the slot while the cancelled run still
	// drains, so a run may exit after a newer one has registered, and
	// only the newest one may clear it.
	refreshMu     sync.Mutex
	refreshCancel context.CancelFunc
	refreshRun    uint64
	refreshDone   atomic.Int64
	refreshTotal  atomic.Int64
	// refreshWG tracks the fire-and-forget refreshCountriesBackground
	// goroutines so Shutdown can drain them: a late SaveFile must not
	// write config.json after the app has stopped (or a test's TempDir
	// is torn down).
	refreshWG sync.WaitGroup
	// Background measured-egress worker for opaque profile kinds (Aether,
	// SNI-spoofing): sequential throwaway-core probes that fill in their
	// real exit-country flags without touching the active connection.
	countryMeasureMu      sync.Mutex
	countryMeasureStop    chan struct{}
	countryMeasureDone    chan struct{}
	countryMeasureWake    chan struct{}
	countryMeasureForce   bool
	countryMeasureAll     bool
	countryMeasureTargets map[string]bool
	// aetherScanMu guards aetherScanCancel: at most one endpoint scan
	// runs at a time, and AetherScanCancel aborts it.
	aetherScanMu     sync.Mutex
	aetherScanCancel context.CancelFunc
	// aetherScanStatusMu guards aetherScanStatus: the live scan
	// progress polled by the Aether tab.
	aetherScanStatusMu sync.Mutex
	aetherScanStatus   AetherScanStatus
	// aetherKeysMu guards aetherKeysCancel: at most one WARP-key renewal
	// runs at a time, and it shares the core's slot with the scan.
	aetherKeysMu     sync.Mutex
	aetherKeysCancel context.CancelFunc
	// aetherKeysStatusMu guards aetherKeysStatus: the live renewal
	// progress polled by the Aether tab.
	aetherKeysStatusMu sync.Mutex
	aetherKeysStatus   AetherKeysStatus
	// aetherSchedMu guards the Aether scan scheduler loop (feature 15).
	aetherSchedMu         sync.Mutex
	aetherSchedStop       chan struct{}
	aetherSchedDone       chan struct{}
	aetherSchedLastDaily  string
	aetherScanHistoryOnce sync.Once
	// sniSchedMu guards the SNI auto-scan scheduler loop, the SNI
	// counterpart of the Aether scheduler state above.
	sniSchedMu        sync.Mutex
	sniSchedStop      chan struct{}
	sniSchedDone      chan struct{}
	sniSchedLastDaily string
	// Feature 46: minimized/tray memory trim state (memory.go).
	memMu        sync.Mutex
	memStats     MemoryStats
	memTrimmed   string
	memTimer     *time.Timer
	memMinimized bool
	// Feature 48: last Connect staged timings.
	connectTraceMu   sync.Mutex
	lastConnectTrace *ConnectTrace
}

// noteError records a startup/tray-level error for LastError.
func (a *App) noteError(msg string) {
	a.lastErrMu.Lock()
	defer a.lastErrMu.Unlock()
	a.lastErr = msg
}

// clearError drops any recorded startup/tray-level error.
func (a *App) clearError() {
	a.lastErrMu.Lock()
	defer a.lastErrMu.Unlock()
	a.lastErr = ""
}

// noteFault reports an unexpected engine death (CoreManager's
// EngineExit callback): log it, and when nothing is connected any more,
// surface it through LastError/Status and revert the system proxy so
// traffic is not pointed at a closed port. Reports are asynchronous and
// can describe an engine a newer connect already replaced (the managers'
// reapers pass their own identity check before CoreManager's generation
// gate runs), so a live session keeps both. The teardown belongs to
// CoreManager.
func (a *App) noteFault(ev EngineExit) {
	msg := ev.Summary()
	a.emitLog("gui", "error", msg)
	if _, _, live := a.cores.Status(); live {
		return
	}
	a.noteError(msg)
	a.revertSystemProxyOnExit("engine exit")
	a.refreshTray()
}

// LastError returns the last startup/tray-level error message
// (empty when none). Bound for the frontend startup banner.
func (a *App) LastError() string {
	a.lastErrMu.Lock()
	defer a.lastErrMu.Unlock()
	return a.lastErr
}

// NewApp wires config store, both core managers, and the log bus.
func NewApp(store *ConfigStore, logCh chan LogEntry) *App {
	a := &App{store: store, logCh: logCh}
	a.singbox = NewSingBoxManager(store.GetSettings().CorePath, logCh)
	a.xray = NewXrayManager(store.GetSettings().XrayPath, "", logCh)
	a.cores = NewCoreManager(a.singbox, a.xray)
	a.spoofMgr = NewSpoofManager(logCh)
	a.cores.SetSpoofManager(a.spoofMgr)
	a.aetherMgr = NewAetherManager(logCh)
	a.cores.SetAetherManager(a.aetherMgr)
	a.psiphonMgr = NewPsiphonManager(logCh)
	a.cores.SetPsiphonManager(a.psiphonMgr)
	a.torMgr = NewTorManager(logCh)
	a.cores.SetTorManager(a.torMgr)
	a.upstreamMgr = NewUpstreamSingBoxManager(logCh)
	a.cores.SetUpstreamSingBoxManager(a.upstreamMgr)
	a.mihomoMgr = NewMihomoManager(logCh)
	a.cores.SetMihomoManager(a.mihomoMgr)
	a.cores.SetFaultHandler(a.noteFault)
	a.geo = NewGeoIP(store.GetSettings().GeoIPDBPath)
	go a.pumpLogs()
	for _, note := range store.StartupNotices() {
		a.emitLog("config", "warn", note)
	}
	return a
}

// ServiceName names the service in Wails logs.
func (a *App) ServiceName() string { return "NekoGo" }

// setOrphanScanDone hands the app the channel the startup orphan scan
// closes when it is done (nil = no scan pending).
func (a *App) setOrphanScanDone(ch chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.orphanScanDone = ch
}

// waitOrphanScan blocks until the startup orphan scan finished (or 3s
// pass, so a hung scan can never block a Connect). No-op when no scan
// is pending.
func (a *App) waitOrphanScan() {
	a.mu.Lock()
	ch := a.orphanScanDone
	a.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
	}
}

// defaultLogBufferCap is the in-memory ring size used unless the Console
// limit is explicitly "No limit" (0), which removes the cap.
const defaultLogBufferCap = 2000

// logBufferCap returns the current in-memory log cap: 0 means unlimited
// (Console limit "No limit"), otherwise the historical 2000-entry ring.
func (a *App) logBufferCap() int {
	if a.store != nil {
		if s := a.store.GetSettings(); s.ConsoleLogLimit != nil && *s.ConsoleLogLimit == 0 {
			return 0
		}
	}
	return defaultLogBufferCap
}

// trimLogBufferLocked drops the oldest non-pinned entries until at most
// maxUnpinned remain. Pinned entries are always kept, so they never count
// against the Console line limit or a memory trim. Caller must hold
// a.logMu. maxUnpinned <= 0 means unlimited.
func (a *App) trimLogBufferLocked(maxUnpinned int) {
	if maxUnpinned <= 0 {
		return
	}
	unpinned := 0
	for _, e := range a.logBuf {
		if !e.Pinned {
			unpinned++
		}
	}
	drop := unpinned - maxUnpinned
	if drop <= 0 {
		return
	}
	kept := make([]LogEntry, 0, len(a.logBuf)-drop)
	for _, e := range a.logBuf {
		if !e.Pinned && drop > 0 {
			drop--
			continue
		}
		kept = append(kept, e)
	}
	a.logBuf = kept
}

// appendLogLocked adds one entry to the in-memory buffer and enforces the
// cap. Caller must hold a.logMu. capN <= 0 means unlimited; pinned entries
// are exempt from eviction.
func (a *App) appendLogLocked(e LogEntry, capN int) {
	a.logSeq++
	e.ID = a.logSeq
	a.logBuf = append(a.logBuf, e)
	a.trimLogBufferLocked(capN)
}

func (a *App) pumpLogs() {
	for e := range a.logCh {
		capN := a.logBufferCap()
		a.logMu.Lock()
		a.appendLogLocked(e, capN)
		a.logMu.Unlock()
		// Advanced Phase H: mirror to the log file when configured
		// (in-memory buffer behavior is unchanged).
		appendLogFile(a.store.GetSettings().LogOutputPath, e)
	}
}

func (a *App) emitLog(source, level, msg string) {
	a.emitLogEntry(LogEntry{Source: source, Level: level, Message: msg, Time: time.Now().Format(time.RFC3339)})
}

// emitLogPinned logs a connection summary that must survive Console Clear,
// the configured line limit, ring eviction and memory trims.
func (a *App) emitLogPinned(source, level, msg string) {
	a.emitLogEntry(LogEntry{Source: source, Level: level, Message: msg, Time: time.Now().Format(time.RFC3339), Pinned: true})
}

func (a *App) emitLogEntry(e LogEntry) {
	capN := a.logBufferCap()
	a.logMu.Lock()
	a.appendLogLocked(e, capN)
	a.logMu.Unlock()
	appendLogFile(a.store.GetSettings().LogOutputPath, e)
}

// AttachWailsApp stores the Wails application handle so OpenURL can reach
// the runtime browser API. Called once from main.go after application.New.
func (a *App) AttachWailsApp(app *application.App) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.wailsApp = app
}

// attachTray links the tray controller created in main.go. A nil
// controller is valid (launch with closeToTray=false skips creation;
// the runtime toggle rebuilds it via trayBuilder). Unexported on
// purpose: a trayController interface parameter cannot be expressed
// in TS bindings, and the frontend never calls this (main.go does).
func (a *App) attachTray(t trayController) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tray = t
}

// setTrayBuilder stores the tray rebuild func under a.mu (BUG-023):
// SetCloseToTray reads it under a.mu, so a plain startup assignment
// races a toggle fired during launch.
func (a *App) setTrayBuilder(b func() trayController) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.trayBuilder = b
}

// setupTrayIfEnabled builds the tray when closeToTray is on and logs
// the skip otherwise, so a fresh launch with false shows no icon at
// all (no create-then-hide flash).
func setupTrayIfEnabled(appSvc *App, build func() trayController) trayController {
	if appSvc.ShouldHideOnClose() {
		return build()
	}
	appSvc.emitLog("tray", "info", "[tray] skipped: closeToTray=false")
	return nil
}

func (a *App) refreshTray() {
	a.mu.Lock()
	t := a.tray
	a.mu.Unlock()
	if t == nil {
		return
	}
	core, id, running := a.cores.Status()
	name := ""
	if id != "" {
		if p, ok := a.store.GetProfile(id); ok {
			name = p.Name
		}
	}
	if rc, ok := t.(*TrayController); ok {
		all := a.store.ListProfiles()
		// Same "most used" order as the Servers rail: successful connects
		// first, then the most recent connect, then name. RefreshServers
		// applies the 25-row window and keeps the active row visible.
		entries := make([]TrayServer, 0, len(all))
		for _, p := range rankProfilesByUsage(all) {
			entries = append(entries, TrayServer{ID: p.ID, Name: p.Name})
		}
		active := ""
		if running {
			active = id
		} else {
			active = a.store.GetSettings().ActiveProfileID
		}
		mode := a.store.GetSettings().ReconnectMode
		canReconnect := !strings.EqualFold(strings.TrimSpace(mode), reconnectOff)
		rc.SetConnectionState(running, a.IsConnectBusy(), name, core, len(all) > 0, canReconnect)
		rc.RefreshServers(entries, active)
		return
	}
	t.SetStatus(running, name, core)
}

// tryBeginConnect claims the connect-in-flight slot atomically. A
// second Connect (double click, tray plus UI, auto-connect racing a
// click) must be refused, not run in parallel: both Starts bump the
// CoreManager epoch and the loser's abort path tears down whatever is
// current — including the winner's freshly started core.
func (a *App) tryBeginConnect(id string, updating bool) (uint64, bool) {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if a.connBusy || (a.coreApply && !updating) {
		return 0, false
	}
	a.connBusy = true
	a.connID = id
	a.connEpoch++
	return a.connEpoch, true
}

func (a *App) beginCoreApply() {
	a.connMu.Lock()
	a.coreApply = true
	a.connMu.Unlock()
}

func (a *App) endCoreApply() {
	a.connMu.Lock()
	a.coreApply = false
	a.connMu.Unlock()
}

func (a *App) connectCurrent(epoch uint64) bool {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return a.connBusy && a.connEpoch == epoch
}

func (a *App) invalidateConnect() {
	a.connMu.Lock()
	a.connEpoch++
	cancel := a.connScanCancel
	a.connScanCancel = nil
	a.connMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// tryBeginImport claims the import slot. A second import is refused
// rather than run in parallel: see the importMu comment on App. Callers
// must pair every success with endImport (defer).
func (a *App) tryBeginImport() bool {
	a.importMu.Lock()
	defer a.importMu.Unlock()
	if a.importBusy {
		return false
	}
	a.importBusy = true
	return true
}

func (a *App) endImport() {
	a.importMu.Lock()
	defer a.importMu.Unlock()
	a.importBusy = false
}

// setConnectBusy marks a Connect as in flight (true) or settled
// (false), returning the current connect epoch. Callers must clear the
// flag (defer) so the UI never sticks on busy.
func (a *App) setConnectBusy(b bool) uint64 {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	a.connBusy = b
	if b {
		a.connEpoch++
	} else {
		a.connID = ""
	}
	return a.connEpoch
}

func (a *App) connectingProfile() string {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if !a.connBusy {
		return ""
	}
	return a.connID
}

// IsConnectBusy reports whether a Connect (user, tray, or auto-connect)
// is currently probing. Bound for the frontend and tray handlers.
func (a *App) IsConnectBusy() bool {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return a.connBusy
}

// --- profiles ---

// ListProfiles returns all stored profiles.
func (a *App) ListProfiles() []Profile { return a.store.ListProfiles() }

// singBoxProtocols are routable without rawOutbound: they mirror the
// mapProfileToSingBoxOutbound switch plus "direct", which
// BuildSingBoxConfig handles by skipping the proxy outbound, and
// "aether", which runs its own engine process and dials it via SOCKS.
var singBoxProtocols = map[string]bool{
	"shadowsocks": true, "vmess": true, "vless": true, "trojan": true,
	"socks": true, "http": true, "direct": true, "aether": true,
	"wireguard": true,
}

// xrayProtocols mirror the mapProfileToXrayOutbound switch.
var xrayProtocols = map[string]bool{
	"vless": true, "vmess": true, "trojan": true, "shadowsocks": true,
	"aether": true, "wireguard": true,
}

// mihomoProtocols mirror the mapProfileToMihomoProxy switch. "direct" is
// absent on purpose: mihomo routes through a proxy group, and a DIRECT
// member would need a rule set NekoGo does not render.
var mihomoProtocols = map[string]bool{
	"vless": true, "vmess": true, "trojan": true, "shadowsocks": true,
	"socks": true, "http": true, "aether": true, "wireguard": true,
}

type coreChoice struct {
	Profile  Profile
	Engine   string
	Fallback bool
	Reason   string
}

// connectCoreLabel names the binaries a Connect actually runs. The
// resolved preference ("custom", "upstream", "xray", "mihomo") selects
// the binary, so the sing-box family cannot be reported as plain
// "sing-box" for both: CoreType.String() reads the same for NekoGo Core
// and the official CLI, which made a NekoGo Core connect look like the
// official sing-box (most visibly on Aether profiles, where the engine
// is separate from the transport core). Aether and SNI spoofing are
// engines in front of a transport, so both legs are named.
func connectCoreLabel(p Profile, settings Settings, choice coreChoice) string {
	singbox := "NekoGo Core"
	if choice.Engine == "upstream" {
		singbox = "upstream sing-box"
	}
	// CoreManager.Start runs the Aether path before the spoof/mihomo/xray
	// branches: the engine is always aether.exe and the transport is
	// picked from the resolved core plus the engine preference. Label it
	// first so an Aether profile never reads as a spoof connect.
	if aetherDriverProfile(&choice.Profile) {
		transport := singbox
		switch {
		case choice.Profile.Core.IsMihomo():
			transport = "mihomo"
		case choice.Profile.Core.IsXray():
			transport = "xray"
		}
		return "aether + " + transport
	}
	if choice.Profile.Core.IsSpoof() {
		driver := ""
		if spoofChain(&choice.Profile, settings) {
			driver = spoofChainDriver(settings)
		}
		// The spoof front's transport: Xray when SpoofXray asks for it
		// (except on a chain, which stays on sing-box), else the
		// sing-box family named by the core preference.
		transport := singbox
		if settings.SpoofXray && driver == "" {
			transport = "xray"
		}
		if driver != "" {
			return "SNI spoof + " + driver + " + " + transport
		}
		return "SNI spoof + " + transport
	}
	transport := singbox
	switch {
	case choice.Profile.Core.IsMihomo():
		transport = "mihomo"
	case choice.Profile.Core.IsXray():
		transport = "xray"
	}
	return transport
}

func normalizeCoreEngine(engine string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "", "custom":
		return "custom", nil
	case "upstream", "xray", "mihomo":
		return strings.ToLower(strings.TrimSpace(engine)), nil
	default:
		return "", fmt.Errorf("coreEngine must be one of custom, upstream, xray, mihomo")
	}
}

// resolveProfileCore uses configuration only; missing binaries and start failures never trigger fallback.
func resolveProfileCore(p *Profile, settings Settings) (coreChoice, error) {
	if p == nil {
		return coreChoice{}, fmt.Errorf("nil profile")
	}
	engine, err := normalizeCoreEngine(settings.CoreEngine)
	if err != nil {
		return coreChoice{}, err
	}
	choice := coreChoice{Profile: *p, Engine: engine}
	if spoofConnectEnabled(p, settings) {
		choice.Profile.Core = CoreSpoof
		if strings.TrimSpace(choice.Profile.RawOutbound) == "" {
			choice.Profile = sanitizeSpoofProfile(choice.Profile)
		}
		return choice, nil
	}
	if raw := strings.TrimSpace(p.RawOutbound); raw != "" {
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			return coreChoice{}, fmt.Errorf("rawOutbound: %w", err)
		}
		if obj == nil {
			return coreChoice{}, fmt.Errorf("rawOutbound: want a JSON object, got null")
		}
		if p.Core.IsMihomo() {
			choice.Profile.Core = CoreMihomo
			choice.Engine = "mihomo"
			return choice, nil
		}
		protocol, _ := obj["protocol"].(string)
		if p.Core.IsXray() || strings.TrimSpace(protocol) != "" {
			choice.Profile.Core = CoreXray
			choice.Engine = "xray"
			return choice, nil
		}
		choice.Profile.Core = CoreSingBox
		switch engine {
		case "upstream":
			if reason := upstreamUnsupportedReason(p); reason != "" {
				choice.Engine = "custom"
				choice.Fallback = true
				choice.Reason = reason
			}
		default:
			choice.Engine = "custom"
		}
		return choice, nil
	}

	protocol := strings.ToLower(strings.TrimSpace(p.Protocol))
	// A finalmask is an Xray stream setting with no sing-box (or
	// mihomo) equivalent. The F&F links depend on it for their
	// two-pass TLS-hello fragmentation, so a profile carrying one must
	// run on Xray regardless of the global engine preference; running
	// it anywhere else silently drops the mask and the connection
	// fails.
	if strings.TrimSpace(p.FinalMask) != "" && !p.Core.IsSpoof() {
		if !xrayProtocols[protocol] {
			return coreChoice{}, fmt.Errorf("protocol %q with a finalmask needs the xray core", protocol)
		}
		choice.Profile.Core = CoreXray
		choice.Engine = "xray"
		return choice, nil
	}
	// dialMode is an Xray streamSettings.sockopt option (PattN by
	// Patterniha; Decoy222 needs patterniha/Xray-core). sing-box/mihomo
	// have no equivalent, so a profile carrying one must run on Xray
	// regardless of the global engine preference. Aether keeps its own
	// field only for link round-tripping.
	if p.DialMode != "" && !p.Core.IsSpoof() && protocol != "aether" {
		if !xrayProtocols[protocol] {
			return coreChoice{}, fmt.Errorf("protocol %q with dialMode needs the xray core", protocol)
		}
		choice.Profile.Core = CoreXray
		choice.Engine = "xray"
		return choice, nil
	}
	supported := false
	switch engine {
	case "custom":
		choice.Profile.Core = CoreSingBox
		supported = singBoxProtocols[protocol]
	case "upstream":
		choice.Profile.Core = CoreSingBox
		supported = singBoxProtocols[protocol] && upstreamUnsupportedReason(p) == ""
	case "xray":
		choice.Profile.Core = CoreXray
		supported = xrayProtocols[protocol]
	case "mihomo":
		choice.Profile.Core = CoreMihomo
		supported = mihomoProtocols[protocol]
	}
	if supported {
		return choice, nil
	}
	if !singBoxProtocols[protocol] {
		return coreChoice{}, fmt.Errorf("protocol %q needs rawOutbound JSON", protocol)
	}
	choice.Profile.Core = CoreSingBox
	choice.Engine = "custom"
	choice.Fallback = true
	choice.Reason = fmt.Sprintf("protocol %q is not supported by %s", protocol, engine)
	return choice, nil
}

// validateProfileForSave rejects profiles the builders cannot route,
// so bad input fails fast at save instead of slowly at Connect/Test
// (integration BUG-007 port, BUG-011 protocol). Profiles carrying a raw
// outbound bypass both checks: the port field is unused by raw
// passthrough and the protocol may be anything the raw JSON describes
// (a rawOutbound-only profile with empty address/port is backend-legal).
func validateProfileForSave(p Profile) error {
	if p.RawOutbound == "" {
		// Aether two-hop and carrier-only profiles name no single
		// endpoint the engine dials: port unused.
		if !aetherPortUnused(p) {
			if p.Port < 1 || p.Port > 65535 {
				return fmt.Errorf("port must be 1..65535 (got %d)", p.Port)
			}
		}
		// CoreSpoof passes any protocol through at save time: the
		// spoof engine only accepts trojan/vless, but that is
		// enforced at Start (clear error), not at save, so the JSON
		// editor never blocks the user's draft.
		if !p.Core.IsSpoof() && !singBoxProtocols[strings.ToLower(strings.TrimSpace(p.Protocol))] {
			return fmt.Errorf("protocol %q needs rawOutbound JSON", p.Protocol)
		}
		if isWireGuardProfile(&p) {
			if err := validateWireGuardProfile(&p); err != nil {
				return err
			}
		}
		// Mux/fragment/fingerprint ride the mapped builders (raw JSON
		// bypasses them, so raw profiles skip these checks — the fields
		// are ignored there, not rendered).
		if err := validateMux(&p); err != nil {
			return err
		}
		if err := validateFragment(&p); err != nil {
			return err
		}
		if err := validateFinalMask(&p); err != nil {
			return err
		}
		if err := validateDialMode(&p); err != nil {
			return err
		}
		if p.Network == "xhttp" {
			if extra := strings.TrimSpace(p.XHTTPExtra); extra != "" {
				var obj map[string]any
				if err := json.Unmarshal([]byte(extra), &obj); err != nil {
					return fmt.Errorf("xhttpExtra: %w", err)
				}
			}
			switch strings.ToLower(strings.TrimSpace(p.XHTTPMode)) {
			case "", "auto", "packet-up", "stream-up", "stream-one":
			default:
				return fmt.Errorf("xhttpMode %q is not supported (use auto, packet-up, stream-up or stream-one)", p.XHTTPMode)
			}
		}
		if err := validateFingerprint(&p); err != nil {
			return err
		}
	}
	return nil
}

// aetherProfileNeedsNoAddress reports whether [p] is an aether profile
// whose settings live in the outer/inner hops instead of an endpoint.
func aetherProfileNeedsNoAddress(p *Profile) bool {
	if p == nil || p.Protocol != "aether" || strings.TrimSpace(p.RawOutbound) != "" || p.Core.IsSpoof() {
		return false
	}
	protocol := aetherEnumDefault(aetherProtocols, p.Aether.Protocol, "wg")
	if aetherIsTwoHops(protocol) {
		_, outer := aetherEndpointParse(p.Aether.WiwOuter)
		_, inner := aetherEndpointParse(p.Aether.WiwInner)
		return outer || inner || (p.Aether.WiwOuter == "" && p.Aether.WiwInner == "")
	}
	return false
}

// SaveProfile creates or updates a profile.
func (a *App) SaveProfile(p Profile) (Profile, error) {
	if p.Name == "" {
		return Profile{}, fmt.Errorf("profile name is required")
	}
	if p.Address == "" && p.RawOutbound == "" && !aetherProfileNeedsNoAddress(&p) {
		return Profile{}, fmt.Errorf("address is required (or rawOutbound JSON)")
	}
	// A CoreSpoof profile rides the Rust engine, which injects its own
	// fake ClientHello and relays the transport bytes itself. Xray-only
	// stream shaping from a decoy source (dialMode, finalmask, TLS
	// fragment) has no place there and would break the engine's
	// ClientHello, so clear it on save too (the generator does the same).
	if p.Core.IsSpoof() && strings.TrimSpace(p.RawOutbound) == "" {
		p = sanitizeSpoofProfile(p)
	}
	if err := validateProfileForSave(p); err != nil {
		return Profile{}, err
	}
	// An explicit id from an older build or a hand-edited backup must
	// still be a safe identifier: it is persisted, used as a map key and
	// passed to the elevated child as --connect.
	if p.ID != "" && !validProfileID(p.ID) {
		return Profile{}, fmt.Errorf("invalid profile id %q", p.ID)
	}
	// PattNG parity: the Aether editor normalizes the settings and
	// rejects what the core would refuse, at save time (AetherFmt.normalize).
	if p.Protocol == "aether" && strings.TrimSpace(p.RawOutbound) == "" {
		if err := normalizeAether(&p); err != nil {
			return Profile{}, err
		}
	}
	if isWireGuardProfile(&p) {
		if err := validateWireGuardProfile(&p); err != nil {
			return Profile{}, err
		}
	}
	// A new profile or a changed dial target invalidates a detected
	// country: an old flag would describe a server the profile no longer
	// dials. Ordinary profiles resolve synchronously from their endpoint
	// before saving so the saved profile already carries the flag when it
	// is returned to the UI. Aether and SNI-spoofing profiles exit where
	// the tunnel/origin lands rather than at the dialled endpoint, so they
	// stay unflagged until a measured connect or manual IP test stamps
	// them; a target change still clears their stale flag.
	existing, exists := a.store.GetProfile(p.ID)
	targetChanged := a.prepareProfileCountryForSave(&p, existing, exists)
	resolved := p.CountryCode != ""
	saved, err := a.store.SaveProfile(p)
	if err != nil {
		return saved, err
	}
	a.clearStaleProfileCountryAfterSave(&saved, targetChanged, resolved)
	if profileCountryNeedsMeasurement(&saved) {
		a.kickCountryMeasurementProfile(saved.ID, false)
	}
	return saved, nil
}

// DeleteProfile removes a profile; refuses while it is connected.
func (a *App) DeleteProfile(id string) error {
	_, activeID, running := a.cores.Status()
	if running && activeID == id {
		return fmt.Errorf("disconnect before deleting the active profile")
	}
	if err := a.store.DeleteProfile(id); err != nil {
		return err
	}
	// BUG-012: a deleted selected-but-idle profile must not linger as
	// the persisted auto-connect target.
	if a.store.GetSettings().ActiveProfileID == id {
		if err := a.store.SetActiveProfileID(""); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("DeleteProfile: clear active profile failed: %v", err))
		}
	}
	return nil
}

// --- settings ---

// GetSettings returns global settings.
func (a *App) GetSettings() Settings { return a.store.GetSettings() }

// SaveSettings persists global settings and refreshes manager paths.
func (a *App) SaveSettings(s Settings) error {
	// BUG-019: reject an out-of-range MixedPort before it is stored
	// (and later truncated to int32 for the proxy RPC).
	if err := validateMixedPort(s.MixedPort); err != nil {
		return err
	}
	// Advanced Phase H: the log level dropdown stores debug | info |
	// warn | error; legacy "warning" configs migrate to "warn" on save.
	if !validLogLevel(s.LogLevel) {
		return fmt.Errorf("logLevel must be one of debug, info, warn, error")
	}
	s.LogLevel = normalizeLogLevel(s.LogLevel)
	if s.ConsoleLogLimit != nil && *s.ConsoleLogLimit < 0 {
		return fmt.Errorf("consoleLogLimit must be zero or greater")
	}
	if s.ConsoleLogLimit == nil {
		s.ConsoleLogLimit = intPtr(defaultConsoleLogLimit)
	}
	if s.MemoryTrimMinutes < 0 {
		return fmt.Errorf("memoryTrimMinutes must be zero or greater")
	}
	// TUN stack (CPU audit #1): fail fast on values sing-tun would
	// reject; empty normalizes to the default ("system") so configs
	// written before the setting existed converge on the cheap stack.
	if !validTunStack(s.TunStack) {
		return fmt.Errorf("tunStack must be one of system, gvisor, mixed")
	}
	s.TunStack = normalizeTunStack(s.TunStack)
	// The rest of the TUN group (tun_config.go): same discipline — a
	// prefix sing-box cannot decode or an MTU it cannot set is refused
	// here, where the GUI can show why, rather than at connect.
	if err := validateTunSettings(&s); err != nil {
		return err
	}
	normalizeTunSettings(&s)
	// Throne parity fields: fail fast on unbindable listen
	// addresses and malformed DNS upstreams (same BUG-019
	// discipline as MixedPort); the listen address normalizes
	// to loopback when empty.
	addr, err := normalizeInboundAddress(s.InboundAddress)
	if err != nil {
		return err
	}
	s.InboundAddress = addr
	// DNS upstreams normalize by trimming only: a pasted value carries
	// surrounding whitespace, and everything beyond that is the
	// renderer's parser's decision (it must accept the same shapes, or
	// a save would be a config that cannot start).
	s.DnsRemote = strings.TrimSpace(s.DnsRemote)
	s.DnsDirect = strings.TrimSpace(s.DnsDirect)
	if err := validateDNSServer(s.DnsRemote); err != nil {
		return err
	}
	if err := validateDNSServer(s.DnsDirect); err != nil {
		return err
	}
	// Global transport overrides: fail fast on values neither core
	// accepts (same BUG-019 discipline as the fields above); normalize
	// case/whitespace so the renderers see canonical values.
	if err := validateGlobalFragment(s); err != nil {
		return err
	}
	if err := validateGlobalFingerprint(s); err != nil {
		return err
	}
	s.FragmentMode = strings.ToLower(strings.TrimSpace(s.FragmentMode))
	s.FragmentLength = strings.TrimSpace(s.FragmentLength)
	s.FingerprintValue = normalizeFingerprint(s.FingerprintValue)
	engine, err := normalizeCoreEngine(s.CoreEngine)
	if err != nil {
		return err
	}
	s.CoreEngine = engine
	// The two sing-box engines are two binaries with two settings:
	// corePath is the custom nekogo_core.exe, upstreamCorePath the
	// official sing-box.exe. A setting naming the other engine's binary
	// is refused at save time instead of failing (or, worse, launching
	// the wrong file) at connect.
	if p := strings.TrimSpace(s.CorePath); p != "" && isOfficialSingBoxName(p) {
		return fmt.Errorf("corePath points at the official sing-box CLI; that binary belongs in upstreamCorePath — corePath is the custom nekogo_core.exe")
	}
	if p := strings.TrimSpace(s.UpstreamCorePath); p != "" && coreImageOwner(p) == "nekogo_core" {
		return fmt.Errorf("upstreamCorePath points at the custom core; the official CLI belongs there — use corePath for the custom core")
	}
	// Chain Psiphon options (Chain tab, advanced mode): same BUG-019
	// discipline — a country aether cannot read is refused at save time,
	// not silently dropped at connect.
	if err := normalizeChainPsiphon(&s); err != nil {
		return err
	}
	if err := normalizeChainTor(&s); err != nil {
		return err
	}
	// One exit chain per leg. A leg has one listener and one child, so a
	// config that arms both drivers is not a choice to weigh: Psiphon
	// wins and the switch that lost is cleared, with the log saying so
	// instead of the UI showing a Tor toggle that does nothing.
	for _, note := range resolveChainDrivers(&s) {
		a.emitLog("chain", "warn", "[chain] "+note)
	}
	// The Reconnect button's mode is a closed set; a config that says
	// anything else means the shape the button has always had.
	if err := normalizeReconnectMode(&s); err != nil {
		return err
	}
	old := a.store.GetSettings()
	if err := a.store.SaveSettings(s); err != nil {
		return err
	}
	// A theme switch has to reach the tray too: its menu is native UI
	// that only follows the app mode Windows was last told
	// (tray_theme_windows.go).
	applyTrayTheme(s.Theme)
	a.singbox.setCorePath(s.CorePath)
	a.xray.setXrayPath(s.XrayPath)
	if s.GeoIPDBPath != old.GeoIPDBPath {
		a.geo.Configure(s.GeoIPDBPath)
	}
	return nil
}

// --- connection ---

// Connect starts the given profile (stops any active core first).
// The busy flag covers the whole probe so the UI/tray can disable
// competing actions; a racing Disconnect aborts the probe via the
// CoreManager epoch instead of deadlocking behind it.
func (a *App) Connect(id string) (retErr error) {
	return a.connect(id, false)
}

func (a *App) connect(id string, updating bool) (retErr error) {
	settings := a.store.GetSettings()
	activeAtStart := settings.ActiveProfileID
	// One Connect at a time. A second one used to run a parallel Start:
	// both bump the CoreManager epoch, and the loser's abort path then
	// stopped whatever was current — including the winner's fresh core,
	// leaving the UI "connected" with nothing running.
	epoch, claimed := a.tryBeginConnect(id, updating)
	if !claimed {
		if updating {
			return fmt.Errorf("a connect is already in progress")
		}
		a.emitLog("gui", "warn", "Connect: another connect is already in progress")
		return fmt.Errorf("a connect is already in progress")
	}
	defer a.refreshTray()
	defer a.setConnectBusy(false)
	trace := a.beginConnectTrace(id)
	defer func() { trace.finish(a, retErr) }()
	a.refreshTray()
	defer func() {
		if a.connectCurrent(epoch) {
			return
		}
		_ = a.cores.Stop()
		a.revertSystemProxyOnExit("cancelled connect")
		retErr = errConnectAborted
	}()
	// A stray core from a crashed session can hold the mixed/API
	// ports. The startup orphan scan reaps those and runs in the
	// background; Feature 48 lets profile lookup, scan-best selection,
	// validation and core resolution overlap it. The wait lands right
	// before the core is spawned, so a port conflict still can never
	// reach the first Connect.
	prepStart := time.Now()
	orphanReady := make(chan struct{})
	go func() {
		a.waitOrphanScan()
		close(orphanReady)
	}()
	if !a.connectCurrent(epoch) {
		return errConnectAborted
	}
	p, ok := a.store.GetProfile(id)
	if !ok {
		a.emitLog("gui", "error", fmt.Sprintf("Connect: profile %q not found", id))
		return fmt.Errorf("profile %q not found", id)
	}
	// Legacy loopback dead-end rescue (Windows: the engine ships as
	// sni-spoof.exe). A loopback config imported before the SNI
	// auto-detect (e.g. trojan://...@127.0.0.1:40443 ws) has no local
	// listener, so sing-box "connects" while every dial is refused.
	// Convert it here through the SAME path as the SNI tab's Start
	// (SpoofUseProfile: eligibility rule + persist + log). A profile
	// whose local port IS alive is a legitimate local chain — never
	// hijack it. This also covers tray + auto-connect, so connecting
	// the legacy profile from anywhere behaves like the tab Start.
	// Settings → SNI spoofing OFF disables both rescues: a loopback
	// address is then the user's own tunnel, not a dead end.
	if runtime.GOOS == "windows" && shouldRescueLoopbackProfile(&p, settings) {
		if saved, err := a.SpoofUseProfile(p.ID); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("Connect: loopback rescue failed: %v", err))
		} else {
			p = saved
		}
	}
	// Direct-domain rescue (the Test-CF fixture): an eligible
	// direct-domain profile imported before the domain auto-detect
	// sits on sing-box and DPI-blocks every direct dial. Convert it
	// here through the SAME path as the SNI tab's Start
	// (SpoofUseProfile), so Connect converges it to the spoof core
	// a fresh import would get. IP literals never rescue (same rule
	// as import: proving CF-fronting needs a live lookup).
	if runtime.GOOS == "windows" && shouldRescueDirectSpoofProfile(&p, settings) {
		if saved, err := a.SpoofUseProfile(p.ID); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("Connect: direct-spoof rescue failed: %v", err))
		} else {
			p = saved
		}
	}
	// Apply the best-ranked Aether scan result when the setting asks for
	// it (feature 15); the stored profile is never rewritten by this.
	p = a.applyBestAetherScanOnConnect(p, settings)
	// Preflight the profile before any engine is spawned. The same
	// findings the editor shows are the reason a stale profile (imported
	// before the rule, hand-edited JSON, a REALITY row on the spoof core)
	// cannot start; reporting them here names the field instead of
	// leaving a generic core error.
	if validation := a.ValidateProfile(p); !validation.OK {
		msg := fmt.Sprintf("Connect: profile %q failed preflight: %s", p.Name, validation.ErrorText())
		a.emitLog("gui", "error", msg)
		a.noteError(msg)
		return errors.New(msg)
	}
	choice, err := resolveProfileCore(&p, settings)
	if err != nil {
		msg := fmt.Sprintf("Connect: core selection failed: %v", err)
		a.emitLog("gui", "error", msg)
		a.noteError(msg)
		return err
	}
	p = choice.Profile
	a.emitLog("gui", "info", fmt.Sprintf("Connect: starting %q via %s", p.Name, connectCoreLabel(p, settings, choice)))
	if choice.Fallback {
		a.emitLog("gui", "warn", fmt.Sprintf("Connect: %s; using NekoGo Core for this connection", choice.Reason))
	}
	// Elevation pre-flight (Windows): the TUN inbound creates a Wintun
	// adapter and the SNI spoof engine loads WinDivert — both need an
	// elevated process, while nekogo.exe ships asInvoker. Refuse BEFORE
	// spawning anything, with an actionable message instead of a cryptic
	// driver error. The frontend offers the existing RelaunchAsAdmin
	// handoff, so persist the requested profile first: the elevated child
	// resumes it through --connect. Xray ignores both, so proxy-only users
	// are never gated.
	if msg := elevationMessage(&p, settings); msg != "" {
		// Feature 44: with the privilege split enabled, TUN/WinDivert stay
		// privileged but run from the elevated helper, so the GUI itself
		// does not need to be elevated.
		if runtime.GOOS == "windows" && settings.PrivilegeSplit && a.EnsureHelperForConnect() {
			a.emitLog("gui", "info", "Connect: privileged TUN/WinDivert operations routed through the elevated helper")
		} else {
			if _, err := a.store.SetActiveProfileIDIfUnchanged(id, activeAtStart); err != nil {
				a.emitLog("gui", "error", fmt.Sprintf("Connect: persist elevation target: %v", err))
			}
			a.emitLog("gui", "error", msg)
			a.noteError(msg)
			return errors.New(msg)
		}
	}
	// Opt-in SNI auto-scan: when enabled on a spoof-engine connect,
	// ping the checked entries in whichever dimensions are configured
	// (IPs, SNIs, or both). Only if a ping fails does the scanner probe
	// the full checked IP × decoy-SNI matrix for another passing pair and
	// pin the fastest one before the engine starts. It runs before the
	// kill switch is armed (armed rules would block the probes) and
	// before the orphan-scan wait. Failure or cancellation leaves the
	// previous selection untouched.
	if settings.SNIAutoScanOnConnect && spoofConnectEnabled(&p, settings) {
		scanStart := time.Now()
		if err := a.autoScanSNIOnConnect(&p, settings, epoch); err != nil {
			return err
		}
		trace.add("sni_auto_scan", scanStart, true)
		if !a.connectCurrent(epoch) {
			return errConnectAborted
		}
		// The scanner persists new stamps and pins through UpdateSNI;
		// CoreManager/SpoofManager render from the settings passed to
		// Start, so refresh the snapshot before going on.
		settings = a.store.GetSettings()
	}
	// Feature 43: fail-closed kill switch (re)armed before the tunnel starts.
	if settings.KillSwitch {
		ksStart := time.Now()
		if err := a.rearmKillSwitchOnConnect(settings); err != nil {
			msg := fmt.Sprintf("Connect: kill switch is enabled but could not be armed: %v", err)
			a.emitLog("gui", "error", msg)
			a.noteError(msg)
			return errors.New(msg)
		}
		trace.add("kill_switch_arm", ksStart, false)
	}
	for _, note := range idleChainNotes(&p, settings) {
		a.emitLog("chain", "warn", "[chain] "+note)
	}
	// Feature 48: preparation is done; only now wait for the orphan scan
	// before spawning anything.
	trace.add("prepare", prepStart, false)
	orphanWaitStart := time.Now()
	<-orphanReady
	trace.add("orphan_scan_wait", orphanWaitStart, true)
	if !a.connectCurrent(epoch) {
		return errConnectAborted
	}
	start := a.cores.Start
	if a.coreStarter != nil {
		start = a.coreStarter
	}
	spawnStart := time.Now()
	if err := start(&p, settings); err != nil {
		if !a.connectCurrent(epoch) || errors.Is(err, errConnectAborted) {
			a.revertSystemProxyOnExit("cancelled connect")
			return errConnectAborted
		}
		a.emitLog("gui", "error", fmt.Sprintf("Connect: core start failed: %v", err))
		// Start tore the previous group down before probing this one, and
		// a deliberate stop reports no EngineExit, so noteFault never runs.
		// With nothing running the OS proxy would point at a closed port
		// until Disconnect or a later successful connect.
		if _, _, running := a.cores.Status(); !running {
			a.revertSystemProxyOnExit("failed connect")
		}
		hint := tunStartHint(err, &p, settings)
		// A failure that offers RelaunchAsAdmin (TUN/spoof driver, or an
		// Aether identity file locked to an earlier elevated run) must
		// persist the requested profile so the elevated child's --connect
		// resume raises this profile and not whichever was active before.
		if strings.Contains(hint.Error(), "requires administrator rights") {
			if _, persistErr := a.store.SetActiveProfileIDIfUnchanged(id, activeAtStart); persistErr != nil {
				a.emitLog("gui", "error", fmt.Sprintf("Connect: persist elevation target: %v", persistErr))
			}
		}
		return hint
	}
	trace.add("engine_start", spawnStart, false)
	if !a.connectCurrent(epoch) {
		return errConnectAborted
	}
	ports := a.ActiveProxyPorts()
	// Mode sync, per connect: TUN and the OS proxy are two ways to feed
	// traffic into the tunnel, so the rendered mode decides which one is
	// used. When the config carries the TUN inbound (tunEnabled or the
	// SNI spoof → exit-chain leg, which always needs TUN) the OS proxy is
	// left off — a proxy pointing at our mixed port would duplicate every
	// connection and route the proxy's own traffic back through the
	// tunnel. An auto-set proxy from a previous connect is cleared; a
	// manually enabled one is the user's choice and stays (Disconnect's
	// contract). Otherwise the remembered SystemProxy setting gates the
	// auto path exactly as before. Do NOT fail Connect when only the OS
	// proxy could not be set — the core is running; the UI surfaces
	// LastError.
	modeStart := time.Now()
	if tunModeFor(&p, settings) {
		if a.getAutoProxy() {
			if err := a.ClearSystemProxy(); err != nil {
				a.emitLog("gui", "error", fmt.Sprintf("auto system proxy disable failed: %v", err))
			} else {
				a.emitLog("gui", "info", "auto system proxy disabled (TUN mode carries all traffic)")
			}
			a.setAutoProxy(false)
		} else {
			a.emitLog("gui", "info", "system proxy left off (TUN mode carries all traffic)")
		}
	} else if settings.SystemProxy {
		if err := a.ensureSystemProxy(ports); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("auto system proxy: %v", err))
		}
	} else {
		a.emitLog("gui", "info", "auto system proxy skipped (SystemProxy=false in settings)")
	}
	if !a.connectCurrent(epoch) {
		return errConnectAborted
	}
	trace.add("mode_sync", modeStart, false)
	// BUG-040: persistence failures must not masquerade as success.
	// The core is running, but restart/auto-connect state would be
	// silently lost — aggregate the errors and return them.
	persistStart := time.Now()
	connectedAt := time.Now().Format(time.RFC3339)
	var persistErrs []error
	// Single-field stamp: the connect probe ran for seconds and the row
	// above predates it — writing the whole snapshot back would revert an
	// edit saved meanwhile (BUG-043 class).
	if _, _, err := a.store.updateProfileFields(id, func(e *Profile) {
		e.LastConnectedAt = connectedAt
		e.ConnectCount++
	}); err != nil {
		msg := fmt.Sprintf("Connect: save last-connected failed: %v", err)
		a.emitLog("gui", "error", msg)
		persistErrs = append(persistErrs, err)
	}
	if _, err := a.store.SetActiveProfileIDIfUnchanged(id, activeAtStart); err != nil {
		msg := fmt.Sprintf("Connect: save active profile failed: %v", err)
		a.emitLog("gui", "error", msg)
		persistErrs = append(persistErrs, err)
	}
	a.refreshTray()
	// Step 4: the spoof legs (engine first, then the sing-box transport
	// via CoreManager) are up — timestamp the completion in the spoof
	// log stream so a slow Connect shows exactly which leg lagged.
	if p.Core.IsSpoof() {
		port := 0
		if a.spoofMgr != nil {
			port = a.spoofMgr.GetListenPort()
		}
		a.emitLog("spoof", "info", fmt.Sprintf("[spoof] connect complete (profile %q, port %d)", p.Name, port))
		a.logSpoofConnected()
		if chain, driver, chainPort := a.cores.ChainRun(); chain {
			a.emitLog(driver, "info", fmt.Sprintf("[%s] chain up (socks 127.0.0.1:%d)", driver, chainPort))
		}
	}
	if !a.connectCurrent(epoch) {
		return errConnectAborted
	}
	// Stamp the country from the MEASURED egress, never from the endpoint
	// the engine dialled. Aether WARP exits where the tunnel lands and an
	// SNI-spoofing profile exits at the origin behind the Cloudflare front,
	// so the front IP's GeoIP country (typically US) can differ from the
	// real exit country (e.g. Iran). The probe runs through the live local
	// proxy, is bounded and best-effort, respects GeoIPAutoDetect, and
	// overrides any earlier endpoint-derived flag. Runtime state only;
	// never fails Connect.
	// Opaque profiles are always measured: their real exit flag is the only
	// valid flag, regardless of the ordinary endpoint auto-detect setting.
	opaqueCountry := profileCountryNeedsMeasurement(&p)
	if opaqueCountry || a.store.GetSettings().GeoIPAutoDetect {
		if r := egressCountryProbe(a); r != nil {
			a.stampMeasuredCountry(p.ID, r, opaqueCountry)
		}
	}
	trace.add("persist", persistStart, false)
	a.clearError()
	if len(persistErrs) > 0 {
		return errors.Join(persistErrs...)
	}
	return nil
}

// tunRequiresAdminMessage is the Connect error shown when TUN is
// enabled but this process cannot create the Wintun adapter. The
// frontend matches the "TUN mode requires administrator rights"
// prefix to offer the existing RelaunchAsAdmin handoff.
const tunRequiresAdminMessage = "TUN mode requires administrator rights. Relaunch NekoGo as administrator?"

// tunNeedsElevation reports whether connecting p will start sing-box
// with the TUN inbound while this GUI process is not elevated. Only
// Windows needs it (Wintun); Xray never renders the TUN inbound, so
// a stale tunEnabled setting must not block a proxy-only profile. An
// elevation-probe failure is NOT treated as unelevated: the connect
// proceeds and a real permission failure is annotated by
// tunStartHint instead.
func tunNeedsElevation(p *Profile, settings Settings) bool {
	// Xray and mihomo never render a TUN inbound, so neither ever needs
	// the Wintun adapter — asking for admin there would gate proxy-only
	// users on a driver they will not use.
	if p == nil || p.Core.IsXray() || p.Core.IsMihomo() || !tunRequiredFor(p, settings) || !guiUnelevated() {
		return false
	}
	// A stored full raw config replaces the rendered config (and the
	// TUN append) entirely, so it never needs the Wintun adapter.
	if _, full, err := rawCoreOverride(settings.CoreOverrides); err == nil && full {
		return false
	}
	return true
}

// spoofRequiresAdminMessage is the Connect error shown when the SNI spoof
// engine would start but this process cannot load its driver. The frontend
// matches the phrase "requires administrator rights" — shared with
// tunRequiresAdminMessage — to offer the RelaunchAsAdmin handoff, so both
// messages must keep that wording.
const spoofRequiresAdminMessage = "SNI spoofing requires administrator rights (the WinDivert driver). Relaunch NekoGo as administrator?"

// spoofNeedsElevation reports whether connecting p starts the SNI spoof
// engine while this GUI process is not elevated. The engine injects fake
// ClientHellos through WinDivert, which loads a kernel driver, so an
// unelevated process gets "Access is denied (code 5)" and every dial dies
// behind a UI that still reports a connection — the shape users describe
// as "connected, but Google and YouTube will not load". The TUN gate never
// covered it: a plain spoof connect renders no TUN inbound, so
// tunRequiredFor is false and the refusal arrived from the driver instead,
// with no admin remedy attached. Probe failures are not treated as
// unelevated, matching tunNeedsElevation.
func spoofNeedsElevation(p *Profile, settings Settings) bool {
	return spoofConnectEnabled(p, settings) && guiUnelevated()
}

// guiUnelevated reports that this process is KNOWN to be unelevated. Off
// Windows there is no driver to load, and a probe failure is never
// reported as unelevated: the operation proceeds and a real permission
// failure surfaces on its own. Every elevation gate uses this so the
// same rule cannot drift between them.
func guiUnelevated() bool {
	if runtime.GOOS != "windows" {
		return false
	}
	elevated, err := guiElevated()
	return err == nil && !elevated
}

// bothRequiresAdminMessage is the SNI spoof → Psiphon chain's refusal:
// the engine loads WinDivert and the chain forces the TUN inbound, so it
// needs Wintun too. Naming only one of the two drivers described only
// half of what the connect cannot do. The phrase "requires administrator
// rights" is what the frontend matches, so it stays verbatim.
const bothRequiresAdminMessage = "This connect requires administrator rights for both drivers " +
	"(WinDivert for SNI spoofing, Wintun for TUN). Relaunch NekoGo as administrator?"

// elevationMessage reports which elevation a connect is missing, or ""
// when it needs none. Connect refuses with it before spawning anything,
// so the three cases cannot be reported inconsistently.
func elevationMessage(p *Profile, settings Settings) string {
	tun := tunNeedsElevation(p, settings)
	spoof := spoofNeedsElevation(p, settings)
	switch {
	case tun && spoof:
		return bothRequiresAdminMessage
	case tun:
		return tunRequiresAdminMessage
	case spoof:
		return spoofRequiresAdminMessage
	}
	return ""
}

// tunStartHint annotates a permission-shaped TUN start failure with
// the admin remedy while preserving the core's exact error (%w).
// sing-box/wintun report these as plain "Access is denied" /
// "CreateAdapter failed" strings; on an unelevated GUI that means the
// Wintun adapter, not a config bug. Config rendering is untouched.
func tunStartHint(err error, p *Profile, settings Settings) error {
	if err == nil || runtime.GOOS != "windows" || p == nil || p.Core.IsXray() || p.Core.IsMihomo() || !tunRequiredFor(p, settings) {
		return err
	}
	// Another path (the Aether identity-file ACL repair) may already have
	// named the elevation remedy; appending the TUN hint would bury it
	// under a second, possibly wrong, instruction.
	if strings.Contains(err.Error(), "requires administrator rights") {
		return err
	}
	if elevated, probeErr := guiElevated(); probeErr == nil && elevated {
		return err
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"access is denied",
		"requires elevation",
		"createadapter",
		"operation not permitted",
		"permission denied",
	} {
		if strings.Contains(lower, needle) {
			return fmt.Errorf("%w (TUN needs administrator rights: relaunch NekoGo as administrator and reconnect)", err)
		}
	}
	return err
}

// Disconnect stops the active core. When the OS proxy was enabled by
// the auto path in Connect (autoProxyOn), it is restored best-effort
// BEFORE stopping the core; a manually-enabled proxy is left
// untouched. The GUI owns the proxy, so no running core is needed to
// revert it.
func (a *App) Disconnect() error {
	return a.disconnectCores(false)
}

// disconnectCores takes the group down. keepChain is the sticky
// reconnect's ask: the SNI spoof chain's exit leg survives the teardown
// and the next connect adopts it. Every other caller passes false, so no
// plain Disconnect can leave a Psiphon or Tor child standing.
func (a *App) disconnectCores(keepChain bool) error {
	a.invalidateConnect()
	if a.getAutoProxy() {
		if err := a.ClearSystemProxy(); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("auto system proxy disable failed: %v", err))
		}
		a.setAutoProxy(false)
	}
	var err error
	if keepChain {
		err = a.cores.StopWithChainKeep()
	} else {
		err = a.cores.Stop()
	}
	a.refreshTray()
	// An Aether tunnel makes throwaway Aether probes return busy while it
	// is up; once it is gone, retry any opaque profiles still lacking a flag.
	a.kickCountryMeasurementAll(false)
	return err
}

// Reconnect restarts the tunnel on the profile the UI says is running.
// What happens to the exit chain in between is Settings.ReconnectMode:
// "restart" (the default, and what the button has always done) takes
// every leg down and raises them again, "sticky" hands the SNI spoof
// chain's Psiphon/Tor child to the connect that follows instead of
// reaping it — a cold Psiphon handshake or Tor consensus fetch is
// minutes, and the thing a person presses this over is the tunnel
// underneath it. "off" is the UI's business (the button is not rendered);
// the call stays a plain reconnect rather than an error, so a stale click
// can never be worse than Connect.
//
// The Aether leg is never in the offer: its chain runs inside the aether
// engine process, so stopping the engine stops the chain with it.
func (a *App) Reconnect(id string) error {
	keep := reconnectKeepsChain(a.store.GetSettings().ReconnectMode)
	if keep {
		if active, driver, port := a.cores.ChainRun(); active {
			a.emitLog("chain", "info", fmt.Sprintf("[chain] reconnect: keeping the %s leg on 127.0.0.1:%d", driver, port))
		} else {
			a.emitLog("chain", "info", "[chain] reconnect: no exit chain is up, so everything starts fresh")
		}
	}
	// A Stop that reports a problem is not a reason to give up: the point
	// of this button is to recover a connection, and Connect stops and
	// replaces whatever is current on its own.
	if err := a.disconnectCores(keep); err != nil {
		a.emitLog("gui", "warn", fmt.Sprintf("Reconnect: stop reported %v, connecting anyway", err))
	}
	connectErr := a.Connect(id)
	if connectErr != nil && keep {
		// A connect that never reached the cores (unknown profile, the
		// busy guard, a pre-flight refusal) leaves the handed-over leg
		// owned by nothing: no group is up, and chainActive would keep
		// reporting a chain the GUI no longer runs. Take it down. A leg
		// that something running does own is left alone — that group is
		// not this call's to reap.
		if _, _, running := a.cores.Status(); !running {
			a.cores.retireChainLeg()
		}
	}
	return connectErr
}

// hasNoAutoConnectArg reports the flag used by RelaunchAsAdminOnly: the
// elevated child starts idle even when AutoConnect is enabled.
func hasNoAutoConnectArg(argv []string) bool {
	for _, arg := range argv {
		if arg == "--no-auto-connect" {
			return true
		}
	}
	return false
}

// RelaunchAsAdminOnly restarts NekoGo elevated without resuming or
// disconnecting anything. Bound for ambient elevation notices (the SNI
// panel's stats card) where the user asked only for an elevated app:
// no auto-connect, no profile switch, no engine restart. Already-elevated
// is an honest error, not a silent no-op.
func (a *App) RelaunchAsAdminOnly() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("elevated relaunch is only supported on Windows")
	}
	if elevated, err := guiElevated(); err == nil && elevated {
		return fmt.Errorf("already running as administrator")
	}
	// --no-auto-connect keeps the elevated child idle even when the
	// AutoConnect setting is on: relaunching is not a request to dial.
	if err := relaunchElevated("--no-auto-connect"); err != nil {
		return err
	}
	a.emitLog("gui", "info", "relaunching as administrator (approve the UAC prompt)")
	a.Shutdown()
	elevateExiter(0)
	return nil
}

// RelaunchAsAdmin restarts NekoGo elevated, resuming the active
// connection when there is one. Bound for the UI (offered when
// unelevated). Already-elevated is an honest error, not a
// silent no-op.
func (a *App) RelaunchAsAdmin() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("elevated relaunch is only supported on Windows")
	}
	if elevated, err := guiElevated(); err == nil && elevated {
		return fmt.Errorf("already running as administrator")
	}
	id := a.store.GetSettings().ActiveProfileID
	if _, pid, running := a.cores.Status(); running && pid != "" {
		id = pid
	}
	_ = a.Disconnect()
	args := []string{}
	if id != "" {
		args = []string{"--connect", id}
	}
	if err := relaunchElevated(args...); err != nil {
		return err
	}
	a.emitLog("gui", "info", "relaunching as administrator (approve the UAC prompt)")
	a.Shutdown()
	elevateExiter(0)
	return nil
}

// parseConnectArg extracts a `--connect <profileID>` argv pair (used
// by the elevated child to resume the pending connect). Pure+testable:
// unknown args are ignored, a dangling flag yields "".
func parseConnectArg(argv []string) string {
	for i, arg := range argv {
		if arg == "--connect" && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

// Status reports core name, active profile id, running flag, and whether
// a Connect is currently in flight (integration BUG-001/002).
func (a *App) Status() map[string]any {
	core, id, running := a.cores.Status()
	connectedAt := int64(0)
	if t := a.cores.ConnectedAt(); !t.IsZero() {
		connectedAt = t.UnixMilli()
	}
	torPct, torBudget := 0, time.Duration(0)
	for _, mgr := range []*AetherManager{a.torMgr, a.aetherMgr} {
		if mgr == nil {
			continue
		}
		pct, budget := mgr.TorBootstrap()
		if pct > torPct || (pct == torPct && budget > torBudget) {
			torPct, torBudget = pct, budget
		}
	}
	return map[string]any{
		"core": core, "profileId": id, "running": running,
		"connectBusy": a.IsConnectBusy(), "lastError": a.LastError(),
		"connectedAt": connectedAt,
		// Bootstrapping Tor (standalone tor.exe or aether's arti) reports
		// its percentage and the readiness budget of the current run, so
		// a first cold fetch that can take minutes shows live progress in
		// the connection card instead of a bare Connecting pill.
		"torBootPct": torPct, "torBootBudgetSec": int64(torBudget / time.Second),
	}
}

// GetStats returns live traffic for the active core.
func (a *App) GetStats() (*Stats, error) { return a.cores.GetStats() }

// --- SNI Spoofing core (sni-spoof.exe, CoreSpoof) ---
//
// The SNI tab drives the engine directly through these bound methods
// (all additive: no existing signature changed). A CoreSpoof Connect
// owns the engine via CoreManager; SpoofStart/SpoofStop control it
// standalone (e.g. probing endpoints before connecting).

// SpoofStatus is the SNI tab status card payload. It always reflects
// real manager state (IsRunning/listen port), never an optimistic
// UI flag.
type SpoofStatus struct {
	Running    bool    `json:"running"`
	ListenPort int     `json:"listenPort"`
	StartedAt  string  `json:"startedAt"`
	Uptime     float64 `json:"uptime"`
	LastError  string  `json:"lastError"`
	// Chain reports the SNI spoof → exit-chain leg on a live connect;
	// ChainDriver names it ("psiphon" or "tor") and ChainPort is that
	// chain's local SOCKS listener.
	Chain       bool   `json:"chain"`
	ChainDriver string `json:"chainDriver"`
	ChainPort   int    `json:"chainPort"`
}

// SpoofGetStatus reports the engine state. It NEVER returns an error
// for "simply not running": the SNI tab polls this every 2s and an
// error there would paint the status card red while idle. Only a
// missing manager (nil in tests) yields the safe default — still
// with a nil error. All reads are mutex-guarded and non-blocking.
func (a *App) SpoofGetStatus() (SpoofStatus, error) {
	if a == nil || a.spoofMgr == nil {
		return SpoofStatus{}, nil
	}
	running := a.spoofMgr.IsRunning()
	st := SpoofStatus{Running: running, LastError: a.spoofMgr.GetLastError()}
	if running {
		st.ListenPort = a.spoofMgr.GetListenPort()
		started := a.spoofMgr.StartedAt()
		if !started.IsZero() {
			st.StartedAt = started.Format(time.RFC3339)
			st.Uptime = time.Since(started).Seconds()
		}
	}
	if a.cores != nil {
		st.Chain, st.ChainDriver, st.ChainPort = a.cores.ChainRun()
	}
	return st, nil
}

// SpoofGetStats returns the last scraped [STATS] snapshot.
func (a *App) SpoofGetStats() (*SpoofStats, error) {
	if a.spoofMgr == nil {
		return nil, fmt.Errorf("sni-spoof manager not wired")
	}
	return a.spoofMgr.GetStats()
}

func (a *App) SpoofClearStats() (*SpoofStats, error) {
	if a.spoofMgr == nil {
		return nil, fmt.Errorf("sni-spoof manager not wired")
	}
	if err := a.spoofMgr.ResetStats(); err != nil {
		return nil, err
	}
	return a.spoofMgr.GetStats()
}

// SpoofGetConfig returns the stored engine options.
func (a *App) SpoofGetConfig() (SNIConfig, error) {
	return a.store.GetSettings().SNIConfig, nil
}

// validSpoofEnums mirrors the Rust validator (CORE_REPORT.md section
// 3): unknown values fail here with the accepted set named, instead
// of dying inside the engine at Start.
//
// These sets are the ENGINE's names, not a memory of them —
// core/src/fake_tcp.rs SUPPORTED_METHODS and core/src/config.rs
// SUPPORTED_FINGERPRINTS are the source of truth. Keeping them from
// drifting matters because the tab offers exactly these values: while
// this list still named v2's double_sni/delayed_retry, had no
// hello_split, and knew only the versioned fingerprint spellings,
// saving Method=hello_split or Fingerprint=chrome was refused here —
// which discarded every knob in the card, not just the refused one.
var (
	validSpoofMethods = []string{"auto", "wrong_seq", "wrong_seq_ttl", "split_seq", "fragmented", "padding", "hello_split", "hostfakesplit", "fakedsplit"}
	validSpoofFPS     = []string{"legacy", "chrome", "firefox"}
	validSpoofQUIC    = []string{"block", "spoof", "passthrough"}
	validSpoofIPMode  = []string{"ipv4", "ipv6", "both"}
)

// retiredSpoofMethods mirrors config::migrate: names v3 deleted are
// rewritten to the engine default instead of rejected, because they
// arrive from a settings file written before the deletion.
var retiredSpoofMethods = map[string]string{
	"delayed_retry": "hello_split",
	"double_sni":    "hello_split",
}

// retiredSpoofFPS folds the pre-v3 versioned spellings onto the names the
// engine still distinguishes — tls.rs maps chrome_120/chrome_124 and
// firefox_122/firefox_124 to the same bytes, and storing the canonical
// name keeps the tab's dropdown showing what is actually saved.
//
// "custom" is the same class of lie: it is not in config.rs
// SUPPORTED_FINGERPRINTS, and tls.rs maps it onto Legacy, so a settings
// file naming it used to save "custom", render TLS_FINGERPRINT "custom",
// have the engine canonicalize it to legacy, and leave the tab showing a
// fingerprint that never existed. Rejecting it outright is not the fix
// either — a rejected card discards every knob in it — so it migrates.
var retiredSpoofFPS = map[string]string{
	"chrome_120":  "chrome",
	"chrome_124":  "chrome",
	"firefox_122": "firefox",
	"firefox_124": "firefox",
	"custom":      "legacy",
}

func spoofEnumOk(v string, valid []string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, e := range valid {
		if v == e {
			return true
		}
	}
	return false
}

// SpoofSetConfig validates and persists the engine options. Empty
// values select the engine's current defaults; other zero values are
// omitted from the generated config.
func (a *App) SpoofSetConfig(cfg SNIConfig) error {
	cfg.Method = strings.ToLower(strings.TrimSpace(cfg.Method))
	cfg.Fingerprint = strings.ToLower(strings.TrimSpace(cfg.Fingerprint))
	cfg.QUICMode = strings.ToLower(strings.TrimSpace(cfg.QUICMode))
	cfg.IPMode = strings.ToLower(strings.TrimSpace(cfg.IPMode))
	// Retired spellings migrate instead of failing the save: they reach
	// here from a settings file written before v3, and refusing them would
	// discard the whole card the same way a rejected dropdown value did.
	if to, ok := retiredSpoofMethods[cfg.Method]; ok {
		cfg.Method = to
	}
	if to, ok := retiredSpoofFPS[cfg.Fingerprint]; ok {
		cfg.Fingerprint = to
	}
	defaults := DefaultSettings().SNIConfig
	if cfg.Method == "" {
		cfg.Method = defaults.Method
	}
	if cfg.Fingerprint == "" {
		cfg.Fingerprint = defaults.Fingerprint
	}
	if cfg.QUICMode == "" {
		cfg.QUICMode = defaults.QUICMode
	}
	if cfg.IPMode == "" {
		cfg.IPMode = defaults.IPMode
	}
	if !spoofEnumOk(cfg.Method, validSpoofMethods) {
		return fmt.Errorf("method must be one of %s", strings.Join(validSpoofMethods, ", "))
	}
	if cfg.Fingerprint != "" && !spoofEnumOk(cfg.Fingerprint, validSpoofFPS) {
		return fmt.Errorf("fingerprint must be one of %s", strings.Join(validSpoofFPS, ", "))
	}
	if cfg.QUICMode != "" && !spoofEnumOk(cfg.QUICMode, validSpoofQUIC) {
		return fmt.Errorf("quicMode must be one of %s", strings.Join(validSpoofQUIC, ", "))
	}
	if cfg.IPMode != "" && !spoofEnumOk(cfg.IPMode, validSpoofIPMode) {
		return fmt.Errorf("ipMode must be one of %s", strings.Join(validSpoofIPMode, ", "))
	}
	if cfg.HandshakeTimeout != 0 && (cfg.HandshakeTimeout < 0.5 || cfg.HandshakeTimeout > 10.0) {
		return fmt.Errorf("handshakeTimeout must be 0.5..10.0 (0 = engine default)")
	}
	if cfg.MaxConnections != 0 && (cfg.MaxConnections < 10 || cfg.MaxConnections > 2000) {
		return fmt.Errorf("maxConnections must be 10..2000 (0 = engine default)")
	}
	if cfg.FakeDelay != 0 && (cfg.FakeDelay < 0.0 || cfg.FakeDelay > 5.0) {
		return fmt.Errorf("fakeDelay must be 0.0..5.0")
	}
	if cfg.SeqOverlap < 0 || cfg.SeqOverlap > 16 {
		return fmt.Errorf("seqOverlap must be 0..16")
	}
	if cfg.PaddingSize < 0 || cfg.PaddingSize > 128 {
		return fmt.Errorf("paddingSize must be 0..128")
	}
	return a.store.UpdateSNI(func(s *Settings) { s.SNIConfig = cfg })
}

// ResetSNIDefaults restores the SNI Spoofing tab's curated Cloudflare
// IP + decoy-SNI lists and the default pin (sni_defaults.go). Scanner
// stamps of surviving entries are preserved; custom and AutoAdded
// entries are dropped by design — this is the explicit "give me the
// fresh list" action. The checked-list scanner never adds or removes
// entries; only the both-lists-empty Auto-Scan pre-built flow appends
// passing entries (marked AutoAdded).
func (a *App) ResetSNIDefaults() error {
	return a.store.UpdateSNI(func(s *Settings) { resetSNIDefaults(s) })
}

// SpoofStart launches the engine standalone for the given profile
// (SNI tab Start button). Refuses while it already runs — the live
// config belongs to whoever started it. The profile must be a
// CoreSpoof profile: the tab only offers those, and anything else
// fails here with the actual core named (never auto-starts with the
// active sing-box profile).
func (a *App) SpoofStart(profileID string) error {
	if a.spoofMgr == nil {
		return fmt.Errorf("sni-spoof manager not wired")
	}
	p, ok := a.store.GetProfile(profileID)
	if !ok {
		return fmt.Errorf("profile %q not found", profileID)
	}
	if !p.Core.IsSpoof() {
		return fmt.Errorf("profile %q is not a CoreSpoof profile (got %s)", p.Name, p.Core.String())
	}
	if !spoofEnabled(a.store.GetSettings()) {
		return fmt.Errorf("SNI spoofing is disabled in Settings → Connection")
	}
	// WinDivert is a kernel driver, so an unelevated process cannot load
	// it. The engine used to answer "Access is denied (code 5)" and the SNI
	// tab reported a driver fault with no route to the remedy the app
	// already has; this is Connect's gate, with the message the dialog
	// keys on.
	if guiUnelevated() {
		return errors.New(spoofRequiresAdminMessage)
	}
	if err := a.spoofMgr.Start(&p, a.store.GetSettings()); err != nil {
		return err
	}
	setSpoofFrontPort(a.spoofMgr.GetListenPort())
	a.emitLog("spoof", "info", fmt.Sprintf("[spoof] standalone start complete (port %d)", a.spoofMgr.GetListenPort()))
	a.logSpoofConnected()
	// No country stamp here: the standalone spoof listener is a raw TCP TLS
	// relay, not a SOCKS/HTTP inbound, so the egress cannot be probed
	// through it and the resolved engine IP is only the dialled front, not
	// the exit. The true flag is stamped by a full Connect's egress probe
	// or a manual IP test on the profile.
	return nil
}

// logSpoofConnected records the resolved (SNI, IP) pair of a running
// SNI-spoof engine as an info line. The frontend's logFormat.ts colors
// the sni:/ip: fields like the Aether connect summary.
func (a *App) logSpoofConnected() {
	if a.spoofMgr == nil {
		return
	}
	ip, sni := a.spoofMgr.GetEndpoint()
	if ip == "" || sni == "" {
		return
	}
	a.emitLogPinned("spoof", "info", fmt.Sprintf("SNI spoofing connected with sni: %s ip: %s", sni, ip))
}

// SpoofStop terminates the standalone engine (SNI tab Stop button).
func (a *App) SpoofStop() error {
	if a.spoofMgr == nil {
		return fmt.Errorf("sni-spoof manager not wired")
	}
	// Refuse to kill the engine out from under a live spoof
	// connection: Disconnect owns that teardown.
	if _, id, running := a.cores.Status(); running {
		if p, ok := a.store.GetProfile(id); ok && p.Core.IsSpoof() {
			return fmt.Errorf("disconnect the spoof connection first")
		}
	}
	port := a.spoofMgr.GetListenPort()
	if err := a.spoofMgr.Stop(); err != nil {
		return err
	}
	// Port-scoped: a newer engine (connect racing the Stop) keeps its port.
	clearSpoofFrontPortIf(port)
	return nil
}

// SpoofUseProfile switches an eligible profile to the SNI spoof core
// (CoreSpoof) and persists it — the SNI tab's one-click fix for
// loopback/chained configs (e.g. trojan://...@127.0.0.1:40443 ws)
// imported before the auto-detect existed, which otherwise dead-end
// on a non-spoof core (nothing listens on the local port). Same
// eligibility rule as the import auto-detect (spoofEligibilityIssue);
// an ineligible profile fails here with the exact missing trait named.
// Already-spoof profiles are a no-op so the UI can call it
// unconditionally before SpoofStart.
func (a *App) SpoofUseProfile(profileID string) (Profile, error) {
	p, ok := a.store.GetProfile(profileID)
	if !ok {
		return Profile{}, fmt.Errorf("profile %q not found", profileID)
	}
	if p.Core.IsSpoof() {
		return p, nil
	}
	if err := spoofEligibilityIssue(&p); err != nil {
		return Profile{}, fmt.Errorf("profile %q: %w", p.Name, err)
	}
	from := p.Core.String()
	p.Core = CoreSpoof
	if strings.TrimSpace(p.RawOutbound) == "" {
		p = sanitizeSpoofProfile(p)
	}
	// Go through App.SaveProfile so the country flag is derived from the
	// profile's new spoof target (pin, non-placeholder address or SNI
	// domain) instead of retaining the old core's placeholder result.
	saved, err := a.SaveProfile(p)
	if err != nil {
		return Profile{}, err
	}
	a.emitLog("spoof", "info", fmt.Sprintf("[spoof] profile %q switched from %s to the SNI spoof core", saved.Name, from))
	return saved, nil
}

// SpoofGetLogs returns buffered engine log lines (sources "spoof" and
// "psiphon") whose ID is newer than [sinceID], so the tab can poll
// incrementally. IDs, not offsets: the buffer is a 2000-entry ring that
// evicts from the head, so an index cursor drifts (skipped or duplicated
// lines) and then freezes for good once it passes the filtered length.
// Same contract as AetherScanLogs.
func (a *App) SpoofGetLogs(sinceID uint64) ([]LogEntry, error) {
	a.logMu.RLock()
	defer a.logMu.RUnlock()
	out := make([]LogEntry, 0, 16)
	for _, e := range a.logBuf {
		if (e.Source == "spoof" || e.Source == "psiphon") && e.ID > sinceID {
			out = append(out, e)
		}
	}
	return out, nil
}

// ListConnections returns active connections (sing-box only) plus whether
// the server capped the list at the newest 500 (P3-3: Truncated=true).
// QueryStats reports lifetime totals including closed connections; this is
// a snapshot of what is connected right now.
func (a *App) ListConnections() (*ConnectionList, error) {
	// CoreManager routes to the upstream CLI manager when that backend
	// is the active one (Clash API rows); the custom core keeps its own
	// Thrift ListConnections RPC.
	return a.cores.ListConnections()
}

// TestProfile measures real end-to-end latency for a profile by sending an
// HTTP probe through a throwaway ephemeral core that is always torn down,
// whether or not this profile is the active connection. The active core
// is never touched: routing the active-profile test through the shared
// server Test RPC meant a Network-tab StopTest cancelled the sibling
// Proxies-tab spinner through the one global test scope (integration
// BUG-008). There is no TCP-connect fallback; a failure returns
// LatencyMs -1 with Error set (nil error) so the UI shows "Failed"
// instead of failing the call. Successful measurements persist
// LastLatency/LastTestedAt to the store.
func (a *App) TestProfile(id string, timeoutMs int) (*TestResult, error) {
	p, ok := a.store.GetProfile(id)
	if !ok {
		return nil, fmt.Errorf("profile %q not found", id)
	}
	if timeoutMs <= 0 {
		timeoutMs = 8000
	}
	settings := a.store.GetSettings()
	url := resolveTestURL(&p, settings)
	// Spoof probes need the same elevation gate as Connect and the SNI
	// tab's Start: WinDivert is a kernel driver, so an unelevated engine
	// exits with "Access denied (code 5)" in about a second. Report the
	// actionable message those paths already use instead of a raw driver
	// error in the row tooltip.
	if probe := spoofProbeProfile(&p, settings); spoofConnectEnabled(probe, settings) && guiUnelevated() {
		res := &TestResult{LatencyMs: -1, Error: spoofRequiresAdminMessage}
		a.emitLog("gui", "warn", fmt.Sprintf("Test %q: %s", p.Name, res.Error))
		return res, nil
	}
	res, err := a.cores.EphemeralURLTest(&p, settings, url, timeoutMs, probeOwnerProxies)
	if err != nil {
		res := &TestResult{LatencyMs: -1, Error: err.Error()}
		a.emitLog("gui", "warn", fmt.Sprintf("Test %q: %s", p.Name, res.Error))
		return res, nil
	}
	if res != nil && res.Error == "" && res.LatencyMs >= 0 {
		// BUG-021: a sub-ms success measures 0 ms, which encoding/json
		// omitempty drops on the wire and the store reads back as
		// never-tested — clamp to 1 ms so the measurement round-trips.
		res.LatencyMs = clampLatencyMs(res.LatencyMs)
		// Stamp only the latency fields: the probe ran for seconds and the
		// snapshot above predates it — saving the whole row would revert an
		// edit saved meanwhile (BUG-043 class).
		if _, _, err := a.store.updateProfileFields(p.ID, func(e *Profile) {
			e.LastLatency = int(res.LatencyMs)
			now := time.Now()
			e.LastTestedAt = &now
		}); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("Test: save latency failed: %v", err))
		}
	}
	if res == nil || res.Error != "" || res.LatencyMs < 0 {
		msg := "failed"
		if res != nil && res.Error != "" {
			msg = res.Error
		}
		a.emitLog("gui", "warn", fmt.Sprintf("Test %q: %s", p.Name, msg))
	}
	return res, nil
}

// clampLatencyMs floors a successful probe at 1 ms (BUG-021): 0 is a
// real sub-ms measurement, but LastLatency omitempty cannot persist it.
func clampLatencyMs(ms int32) int32 {
	if ms < 1 {
		return 1
	}
	return ms
}

// resolveTestURL picks the latency probe target: per-profile override,
// then the global settings override, then the built-in default.
func resolveTestURL(p *Profile, s Settings) string {
	if p != nil && p.TestURL != "" {
		return p.TestURL
	}
	if s.TestUrl != "" {
		return s.TestUrl
	}
	return defaultTestURL
}

// --- Advanced Mode Phase C: core network tools (Console -> Network) ---

// activeNetworkTarget resolves the running connection's profile and
// settings for tools that probe the ACTIVE core. All Phase C tools
// require a live connection.
func (a *App) activeNetworkTarget() (Profile, Settings, error) {
	_, id, running := a.cores.Status()
	if !running {
		return Profile{}, Settings{}, fmt.Errorf("no active connection")
	}
	p, ok := a.store.GetProfile(id)
	if !ok {
		return Profile{}, Settings{}, fmt.Errorf("active profile %q not found", id)
	}
	return p, a.store.GetSettings(), nil
}

// fillCountryName fills an IPTestResult's English country name from the
// local GeoIP DB (best-effort: empty when the DB is missing).
func (a *App) fillCountryName(r *IPTestResult) {
	if r == nil || r.IP == "" || r.Country != "" || a.geo == nil {
		return
	}
	if _, name, _ := a.geo.Lookup(r.IP); name != "" {
		r.Country = name
	}
}

// StartIPTest probes the egress IP through the active core (sing-box
// IPTest RPC; client-side proxy probe for xray). A successful result is
// an explicit measurement of the active profile's egress, so it stamps
// that profile's country even when GeoIPAutoDetect is off.
func (a *App) StartIPTest() (*IPTestResult, error) {
	p, settings, err := a.activeNetworkTarget()
	if err != nil {
		return nil, err
	}
	r, err := ipTestProbe(a, &p, settings)
	if err != nil {
		return nil, err
	}
	if r != nil {
		a.fillCountryName(r)
		a.stampMeasuredCountry(p.ID, r, true)
	}
	return r, nil
}

// StartSpeedTest measures throughput through the active core (sing-box
// SpeedTest RPC; client-side download probe for xray).
func (a *App) StartSpeedTest() (*SpeedTestResult, error) {
	if _, _, err := a.activeNetworkTarget(); err != nil {
		return nil, err
	}
	return a.cores.SpeedTest()
}

// StartURLTest probes url through the active core (sing-box Test RPC;
// running-proxy probe for xray). Empty url falls back to the
// profile/settings/default chain, resolved against the ACTIVE profile
// (integration BUG-006): passing nil bypassed a per-profile testUrl
// override set in the profile form.
func (a *App) StartURLTest(url string, timeoutMs int) (*URLTestResult, error) {
	p, settings, err := a.activeNetworkTarget()
	if err != nil {
		return nil, err
	}
	if url == "" {
		url = resolveTestURL(&p, settings)
	}
	return a.cores.URLTest(url, timeoutMs)
}

// StopTest cancels the in-flight Network-tab probe, if any: the engine
// probe (server testCtx for sing-box, local probe ctx for xray) plus
// any network-owned ephemeral probe. Proxies-owned ephemeral probes
// (TestProfile rows) are deliberately NOT cancelled here — a Network
// Stop must not kill the sibling tab's spinner (integration BUG-008).
func (a *App) StopTest() error {
	abortedEph := a.cores.StopEphemeralTests(probeOwnerNetwork)
	err := a.cores.StopTest()
	if err != nil && abortedEph {
		return nil
	}
	return err
}

// LastNetworkResults returns the last-known tool results without
// running anything (sing-box reporter reads; xray cache). Best-effort
// seeding call for the Network tab: idle yields an empty non-nil struct.
func (a *App) LastNetworkResults() (*LastNetworkResults, error) {
	if a.cores == nil {
		return &LastNetworkResults{}, nil
	}
	out, err := a.cores.LastNetwork()
	if err != nil {
		return nil, err
	}
	a.fillCountryName(out.IP)
	return out, nil
}

// --- Advanced Mode Phase D: system tools (Console -> System) ---

// IsPrivileged reports elevation: the core process via RPC when
// sing-box runs, otherwise this GUI process. Bound for the UI.
func (a *App) IsPrivileged() (bool, error) {
	return a.cores.IsPrivileged()
}

// GetSystemProxyState reports whether the OS proxy is ON *and ours*
// (integration BUG-010). It used to return the raw ProxyEnable switch,
// which a corporate or third-party proxy also sets: the toggle then
// showed ON, the user clicked it off, ClearSystemProxy rightly refused
// to revert a proxy it never installed — and the card painted "Off"
// while that foreign proxy kept steering the browser. osProxyOwned is
// the same predicate Connect's auto path uses, so the two can no longer
// disagree about who owns the switch.
func (a *App) GetSystemProxyState() (bool, error) {
	return a.osProxyOwned()
}

// EnableSystemProxyGUI applies the OS proxy for the currently running
// core's ports (manual Console -> System toggle, any core). When no
// core is running yet it falls back to the configured mixed port so the
// switch works without connecting: the OS proxy starts working the
// moment a Connect brings the inbound up. It also remembers
// SystemProxy=true so the next Connect keeps the OS proxy on instead of
// second-guessing the user.
func (a *App) EnableSystemProxyGUI() error {
	p := a.ActiveProxyPorts()
	if p.HTTP <= 0 && p.SOCKS <= 0 {
		port := a.store.GetSettings().MixedPort
		if port <= 0 {
			return fmt.Errorf("no mixed port configured: set a valid port before enabling the system proxy")
		}
		p = ProxyPorts{HTTP: port, SOCKS: port, Mixed: true}
	}
	if err := a.SetSystemProxy(p); err != nil {
		return err
	}
	return a.rememberSystemProxy(true)
}

// DisableSystemProxyGUI reverts the OS proxy set via the GUI path. It
// also remembers SystemProxy=false so the next Connect leaves the OS
// proxy untouched instead of forcing it back on.
func (a *App) DisableSystemProxyGUI() error {
	if err := a.ClearSystemProxy(); err != nil {
		return err
	}
	return a.rememberSystemProxy(false)
}

// rememberSystemProxy persists the SystemProxy setting (best-effort
// sync of the in-memory copy on store failure, so the running session
// and the next launch agree). Failures are logged, never fatal to the
// toggle that just succeeded.
func (a *App) rememberSystemProxy(on bool) error {
	s := a.store.GetSettings()
	if s.SystemProxy == on {
		return nil
	}
	s.SystemProxy = on
	if err := a.store.SaveSettings(s); err != nil {
		a.emitLog("gui", "warn", fmt.Sprintf("remember system proxy failed: %v", err))
		return err
	}
	return nil
}

// setAutoProxy records whether this session enabled the OS proxy.
func (a *App) setAutoProxy(on bool) {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	a.autoProxyOn = on
}

// getAutoProxy reports whether this session enabled the OS proxy.
func (a *App) getAutoProxy() bool {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return a.autoProxyOn
}

// SetSystemDNS applies (clear=false) or restores (clear=true) the
// core's local DNS. NOTE: the Thrift request carries only the clear
// flag — no address field exists server-side — so this takes a bool,
// not the addr string the Phase D draft assumed.
func (a *App) SetSystemDNS(clear bool) error {
	return a.cores.SetSystemDNS(clear)
}

// IsSupported probes one capability name ("wireguard", "naive",
// "tailscale", ...): server-side when sing-box runs, otherwise the
// exact local mirror (only "naive" is a real check there).
func (a *App) IsSupported(kind string) (bool, error) {
	if kind == "" {
		return false, fmt.Errorf("empty capability")
	}
	return a.cores.IsSupported(kind)
}

// CacheHTTP fetches url into the core ruleset cache, returning the
// local path. Sing-box only.
func (a *App) CacheHTTP(url string) (string, error) {
	return a.cores.CacheHTTP(url)
}

// --- link import (share links + subscriptions) ---

// PreviewLinks parses pasted text without persisting anything, and
// attaches the same preflight findings SaveProfile would raise so the
// modal can explain a link the core will refuse before Import runs.
func (a *App) PreviewLinks(text string) (*LinkImportResult, error) {
	profiles, invalid := previewText(text, "")
	return &LinkImportResult{
		Profiles: profiles,
		Invalid:  invalid,
		Issues:   a.previewIssues(profiles),
	}, nil
}

// saveImportedProfile persists one profile that came from a link or a
// subscription feed.
//
// Imports used to call the store directly, so a link the core builders
// cannot route (mux together with an xtls flow, an out-of-range mux
// concurrency, an Aether profile that never went through normalizeAether)
// was saved, listed in Proxies, and only failed at Connect with a message
// about a field the user never saw. Validate the same way the profile
// editor does and let the caller count the rejection as invalid.
func (a *App) prepareImportedProfile(p Profile) (Profile, error) {
	if p.Protocol == "aether" && strings.TrimSpace(p.RawOutbound) == "" {
		if err := normalizeAether(&p); err != nil {
			return Profile{}, err
		}
	}
	if isWireGuardProfile(&p) {
		if err := validateWireGuardProfile(&p); err != nil {
			return Profile{}, err
		}
	}
	if err := validateProfileForSave(p); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func (a *App) saveImportedProfiles(candidates []Profile, known map[string]bool) ([]Profile, int, bool, []ImportIssue) {
	pending := make([]Profile, 0, len(candidates))
	invalid := 0
	failed := false
	var issues []ImportIssue

	// Index existing profiles by connection identity without stream shaping.
	// Older imports parsed dialMode/finalmask late or not at all and stored
	// Decoy222 / IPv6 oob profiles without them, leaving the profile on the
	// sing-box default. A feed refresh now fills the missing shaping in place
	// (preserving the profile id, name and runtime stats) instead of either
	// skipping it as a duplicate or adding a second row.
	existing := a.store.ListProfiles()
	existingByID := make(map[string]Profile, len(existing))
	byBase := make(map[string][]string, len(existing))
	for _, e := range existing {
		existingByID[e.ID] = e
		if e.Core.IsSpoof() || strings.TrimSpace(e.RawOutbound) != "" {
			continue
		}
		k := importBaseKey(&e)
		byBase[k] = append(byBase[k], e.ID)
	}
	upgradeAt := make(map[string]int)
	var upgradeList []Profile
	upgraded := 0

	for _, p := range candidates {
		prepared, err := a.prepareImportedProfile(p)
		if err != nil {
			invalid++
			failed = true
			issues = append(issues, ImportIssue{
				Profile:  p.Name,
				Severity: issueError,
				Message:  err.Error(),
			})
			continue
		}
		key := dedupeKey(&prepared)
		// Check the existing store before the exact-key duplicate check:
		// an old profile can share the normalized dedupe key (promo path
		// was cleaned by the parser) while still missing dialMode/finalmask,
		// so it needs the in-place upgrade rather than an early skip.
		if ids := byBase[importBaseKey(&prepared)]; len(ids) > 0 {
			chosenID := ""
			for _, id := range ids {
				e := existingByID[id]
				if at, ok := upgradeAt[id]; ok {
					e = upgradeList[at]
				}
				if _, changed := mergeImportedStreamShaping(e, prepared); !changed {
					continue
				}
				if chosenID == "" || e.Name == prepared.Name {
					chosenID = id
					if e.Name == prepared.Name {
						break
					}
				}
			}
			if chosenID != "" {
				merged := existingByID[chosenID]
				if at, ok := upgradeAt[chosenID]; ok {
					merged = upgradeList[at]
				}
				merged, _ = mergeImportedStreamShaping(merged, prepared)
				if at, ok := upgradeAt[chosenID]; ok {
					upgradeList[at] = merged
				} else {
					upgradeAt[chosenID] = len(upgradeList)
					upgradeList = append(upgradeList, merged)
				}
				existingByID[chosenID] = merged
				known[key] = true
				known[dedupeKey(&merged)] = true
				upgraded++
				continue
			}
		}
		if known[key] {
			continue
		}
		known[key] = true
		// Warnings describe a profile that was saved anyway; errors here
		// would already have been returned by prepareImportedProfile.
		for _, issue := range profileValidation(prepared).Issues {
			if issue.Severity == issueWarning {
				issues = append(issues, ImportIssue{
					Profile:  prepared.Name,
					Severity: issue.Severity,
					Message:  issue.Message,
				})
			}
		}
		pending = append(pending, prepared)
	}
	if len(upgradeList) == 0 && len(pending) == 0 {
		return nil, invalid, failed, issues
	}
	// Resolve and stamp countries on the newly added profiles before the
	// batch write, so the import result and the UI already show flags.
	a.stampProfileCountries(pending)
	batch := make([]Profile, 0, len(upgradeList)+len(pending))
	batch = append(batch, upgradeList...)
	batch = append(batch, pending...)
	saved, err := a.store.SaveProfiles(batch)
	if err != nil {
		return nil, invalid + len(pending), true, issues
	}
	if upgraded > 0 {
		a.emitLog("gui", "info", fmt.Sprintf("Import: upgraded stream shaping on %d existing profile(s)", upgraded))
	}
	for _, p := range saved {
		if profileCountryNeedsMeasurement(&p) {
			a.kickCountryMeasurementProfile(p.ID, false)
		}
	}
	return saved[len(upgradeList):], invalid, false, issues
}

// ImportLinks parses pasted text, records subscription URLs, and saves all
// new profiles (deduplicated against the existing store).
func (a *App) ImportLinks(text string) (*LinkImportResult, error) {
	return a.importLinks(text, "")
}

// ImportLinksNamed is ImportLinks with a display name for the subscription
// feed(s) in text. The Subscription tab uses it so a feed can be named while
// it is first pasted instead of only through Edit afterwards. An empty name
// keeps the old host-as-name behavior.
func (a *App) ImportLinksNamed(text, name string) (*LinkImportResult, error) {
	return a.importLinks(text, strings.TrimSpace(name))
}

func (a *App) importLinks(text, name string) (*LinkImportResult, error) {
	if !a.tryBeginImport() {
		return nil, fmt.Errorf("another import is already running")
	}
	defer a.endImport()
	direct, subs := collectLinks(text)
	known := map[string]bool{}
	for _, e := range a.store.ListProfiles() {
		known[dedupeKey(&e)] = true
	}
	var candidates []Profile
	invalid := 0
	for _, ln := range direct {
		p, err := parseOneLink(ln)
		if !usableParsedLink(p, err) {
			invalid++
			continue
		}
		candidates = append(candidates, *p)
	}
	for _, su := range subs {
		added, bad, err := a.importSubscription(su, name)
		if err != nil {
			invalid++
			continue
		}
		invalid += bad
		candidates = append(candidates, added...)
	}
	out, bad, _, issues := a.saveImportedProfiles(candidates, known)
	invalid += bad
	a.emitLog("gui", "info", fmt.Sprintf("Import: %d new profiles, %d invalid", len(out), invalid))
	return &LinkImportResult{Profiles: out, Invalid: invalid, Issues: issues}, nil
}

// importSubscription fetches one URL, parses it, and records the subscription.
// name, when non-empty, is the feed's display name; otherwise the URL host is
// used as before.
func (a *App) importSubscription(rawURL, name string) ([]Profile, int, error) {
	lines, info, err := fetchSubscription(rawURL)
	if err != nil {
		a.emitLog("gui", "warn", "subscription "+subLabel(rawURL)+" failed: "+subFetchError(err))
		return nil, 0, err
	}
	u := urlParseHost(rawURL)
	name = strings.TrimSpace(name)
	if name == "" {
		name = u
	}
	// Record first, then group: the group is the FEED, and its display
	// name is what the record carries. UpdateSubscriptions already stamps
	// sub.Name, so stamping the host here meant that renaming a feed (a
	// rename regroups the profiles it already imported) and refreshing it
	// dropped the new nodes back into a second group named
	// "provider.example.com" next to "My VPN".
	a.recordSubscription(rawURL, name, info)
	group := name
	if group == "" {
		group = rawURL
	}
	for _, s := range a.store.GetSettings().Subscriptions {
		if s.URL == rawURL && s.Name != "" {
			group = s.Name
			break
		}
	}
	var out []Profile
	invalid := 0
	for _, ln := range lines {
		p, err := parseOneLink(ln)
		if !usableParsedLink(p, err) {
			invalid++
			continue
		}
		p.Group = group
		p.SubURL = rawURL
		out = append(out, *p)
	}
	return out, invalid, nil
}

func (a *App) recordSubscription(rawURL, name string, info SubUserInfo) {
	if name == "" {
		name = rawURL
	}
	// BUG-043: atomic locked RMW on the store — no copy-modify-
	// SaveSettings window for a concurrent settings edit to fall into.
	// A re-imported feed already exists (AddSubscription no-ops), so
	// the timestamp + usage refresh below keeps quota/expiry current.
	now := time.Now().Format(time.RFC3339)
	if _, err := a.store.AddSubscription(Subscription{
		URL:           rawURL,
		Name:          name,
		UpdatedAt:     now,
		UsageUpload:   info.Upload,
		UsageDownload: info.Download,
		UsageTotal:    info.Total,
		UsageExpire:   info.Expire,
	}); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("save settings: %v", err))
		return
	}
	if _, err := a.store.TouchSubscription(rawURL, now, info); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("save settings: %v", err))
	}
}

// UpdateSubscriptions re-fetches every recorded subscription and saves profiles
// not already in the store. It returns only the newly added profiles.
func (a *App) UpdateSubscriptions() (*LinkImportResult, error) {
	if !a.tryBeginImport() {
		return nil, fmt.Errorf("another import is already running")
	}
	defer a.endImport()
	// Snapshot the subscription list; each timestamp touch below is an
	// atomic locked RMW (BUG-043) instead of a copy-modify-SaveSettings
	// of the whole Settings that would drop concurrent settings edits.
	subs := a.store.GetSettings().Subscriptions
	if len(subs) == 0 {
		return &LinkImportResult{}, nil
	}
	known := map[string]bool{}
	for _, e := range a.store.ListProfiles() {
		known[dedupeKey(&e)] = true
	}
	var candidates []Profile
	invalid := 0
	for _, sub := range subs {
		if !sub.IsEnabled() {
			continue
		}
		lines, info, err := fetchSubscription(sub.URL)
		if err != nil {
			a.emitLog("gui", "warn", "subscription "+subLabel(sub.URL)+" not updated: "+subFetchError(err))
			invalid++
			continue
		}
		for _, ln := range lines {
			p, err := parseOneLink(ln)
			if !usableParsedLink(p, err) {
				invalid++
				continue
			}
			p.Group = sub.Name
			p.SubURL = sub.URL
			candidates = append(candidates, *p)
		}
		if _, err := a.store.TouchSubscription(sub.URL, time.Now().Format(time.RFC3339), info); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("save settings: %v", err))
		}
	}
	out, bad, _, issues := a.saveImportedProfiles(candidates, known)
	invalid += bad
	a.emitLog("gui", "info", fmt.Sprintf("Subscriptions updated: %d new profiles", len(out)))
	return &LinkImportResult{Profiles: out, Invalid: invalid, Issues: issues}, nil
}

// ListSubscriptions returns the recorded subscription URLs.
func (a *App) ListSubscriptions() []Subscription {
	return a.store.GetSettings().Subscriptions
}

// EditSubscription renames a feed and/or repoints it at a new URL.
// Order matters: a URL change imports the new feed first, so a fetch
// failure leaves the old record intact; only then the name is applied,
// the old record dropped, and already-imported profiles regrouped
// (their Group was stamped at import time).
func (a *App) EditSubscription(oldURL, newURL, name string) (*LinkImportResult, error) {
	oldURL = strings.TrimSpace(oldURL)
	newURL = strings.TrimSpace(newURL)
	name = strings.TrimSpace(name)
	if oldURL == "" {
		return nil, fmt.Errorf("subscription not found")
	}
	if newURL == "" {
		return nil, fmt.Errorf("subscription URL required")
	}
	if !a.tryBeginImport() {
		return nil, fmt.Errorf("another import is already running")
	}
	defer a.endImport()
	// The display name to keep: the user's new one, else the old one.
	oldName := ""
	for _, s := range a.store.GetSettings().Subscriptions {
		if s.URL == oldURL {
			oldName = s.Name
			break
		}
	}
	effName := name
	if effName == "" {
		effName = oldName
	}
	res := &LinkImportResult{}
	if newURL != oldURL {
		alreadyRecorded := false
		for _, s := range a.store.GetSettings().Subscriptions {
			if s.URL == newURL {
				alreadyRecorded = true
				break
			}
		}
		added, invalid, err := a.importSubscription(newURL, "")
		if err != nil {
			return nil, err
		}
		res.Invalid = invalid
		rollbackNewRecord := func() error {
			if alreadyRecorded {
				return nil
			}
			_, err := a.store.DeleteSubscription(newURL)
			return err
		}
		// A transport/status/empty-body failure already bailed above. This
		// is the quieter one: a typo'd path, a rotated token page or a
		// Clash-YAML answer returns 200 with "://" in the body and parses
		// to zero usable links — and the rest of this call would delete
		// the working record and re-stamp every one of its profiles onto
		// the dead URL. importSubscription recorded that URL too, so undo
		// that unless it was a feed in its own right before this call.
		if len(added) == 0 {
			if err := rollbackNewRecord(); err != nil {
				return res, err
			}
			return res, fmt.Errorf("the new address yielded no usable profiles (%d links rejected); the feed stays on its old address", invalid)
		}
		known := map[string]bool{}
		for _, e := range a.store.ListProfiles() {
			known[dedupeKey(&e)] = true
		}
		for i := range added {
			if effName != "" {
				added[i].Group = effName
			}
		}
		saved, bad, saveFailed, issues := a.saveImportedProfiles(added, known)
		res.Profiles = saved
		res.Invalid += bad
		res.Issues = append(res.Issues, issues...)
		if saveFailed && len(res.Profiles) == 0 {
			if err := rollbackNewRecord(); err != nil {
				return res, err
			}
			return res, fmt.Errorf("none of the new profiles could be saved (%d links rejected); the feed stays on its old address", res.Invalid)
		}
	}
	// A URL change records the feed under its host name, so keep the
	// kept/entered name even when it matches the old record's.
	if effName != "" && (newURL != oldURL || effName != oldName) {
		if _, err := a.store.RenameSubscription(newURL, effName); err != nil {
			return res, err
		}
	}
	if newURL != oldURL {
		if _, err := a.store.DeleteSubscription(oldURL); err != nil {
			return res, err
		}
		// Profiles imported from the old URL follow the repoint so a
		// later delete-with-configs still matches them precisely.
		if _, err := a.store.RepointSubscriptionProfiles(oldURL, newURL); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("repoint profiles: %v", err))
		}
	}
	// Profiles imported before the rename still carry the old group
	// name — move them over so the Proxies tab shows one coherent
	// group per feed. Only the ones this feed owns: matching the name
	// alone used to re-file a second feed sharing that display name and
	// every hand-picked profile in a remark group of the same name.
	if effName != "" && oldName != "" && effName != oldName {
		if _, err := a.store.RenameFeedProfiles(newURL, oldName, effName); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("regroup profiles: %v", err))
		}
	}
	label := effName
	if label == "" {
		label = newURL
	}
	a.emitLog("gui", "info", fmt.Sprintf("Subscription saved: %s", label))
	return res, nil
}

// DeleteSubscription removes a recorded feed. With alsoProfiles the
// profiles imported from it are deleted as well (matched by SubURL,
// plus the group-name fallback for legacy imports); the count of
// deleted profiles is returned. A connected profile refuses deletion
// (same contract as DeleteProfile).
func (a *App) DeleteSubscription(url string, alsoProfiles bool) (int, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return 0, fmt.Errorf("subscription URL required")
	}
	name := ""
	found := false
	for _, s := range a.store.GetSettings().Subscriptions {
		if s.URL == url {
			name, found = s.Name, true
			break
		}
	}
	if !found {
		return 0, fmt.Errorf("subscription %q not found", url)
	}
	n := 0
	if alsoProfiles {
		if _, activeID, running := a.cores.Status(); running && activeID != "" {
			for _, p := range a.store.ListProfiles() {
				if p.ID == activeID && profileFromSubscription(&p, url, name) {
					return 0, fmt.Errorf("disconnect before deleting the active profile")
				}
			}
		}
		var err error
		n, err = a.store.DeleteProfilesBySource(url, name)
		if err != nil {
			return n, err
		}
		// BUG-012: a deleted selected-but-idle profile must not linger
		// as the persisted auto-connect target.
		if active := a.store.GetSettings().ActiveProfileID; active != "" {
			if _, ok := a.store.GetProfile(active); !ok {
				if err := a.store.SetActiveProfileID(""); err != nil {
					a.emitLog("gui", "error", fmt.Sprintf("DeleteSubscription: clear active profile failed: %v", err))
				}
			}
		}
	}
	if _, err := a.store.DeleteSubscription(url); err != nil {
		return n, err
	}
	label := name
	if label == "" {
		label = url
	}
	a.emitLog("gui", "info", fmt.Sprintf("Subscription removed: %s (%d configs deleted)", label, n))
	return n, nil
}

// SetSubscriptionEnabled pauses/resumes a feed: disabled feeds stay
// listed and manually updatable, but Update All and the auto-update
// timer skip them.
func (a *App) SetSubscriptionEnabled(url string, enabled bool) error {
	url = strings.TrimSpace(url)
	if url == "" {
		return fmt.Errorf("subscription URL required")
	}
	ok, err := a.store.SetSubscriptionEnabled(url, enabled)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("subscription %q not found", url)
	}
	return nil
}

// --- GeoIP country detection (Stage 3) ---

// DetectCountry resolves and persists the country for one profile.
// Returns the updated profile. A missing DB or unresolvable address
// is not an error — the profile comes back unchanged.
func (a *App) DetectCountry(id string) (*Profile, error) {
	p, ok := a.store.GetProfile(id)
	if !ok {
		return nil, fmt.Errorf("profile %q not found", id)
	}
	// Aether and SNI-spoofing profiles have no endpoint-derived country:
	// their flag is only set from a measured egress (connect probe or a
	// manual IP test), never from the dialled front host. An explicit
	// per-profile request queues a fresh egress measurement; the result
	// arrives through the profiles-changed event.
	if profileCountryHost(&p, a.store.GetSettings()) == "" {
		if profileCountryNeedsMeasurement(&p) {
			a.kickCountryMeasurementProfile(p.ID, true)
		}
		return &p, nil
	}
	updated, err := countryLookup(a, &p)
	if err != nil {
		return &p, err
	}
	if !updated {
		return &p, nil
	}
	if p.CountryAt == nil {
		now := time.Now()
		p.CountryAt = &now
	}
	saved, ok, err := a.store.updateProfileFields(p.ID, func(e *Profile) {
		e.CountryCode = p.CountryCode
		e.CountryName = p.CountryName
		e.CountryAt = p.CountryAt
	})
	if err != nil {
		return &p, err
	}
	if !ok {
		return &p, fmt.Errorf("profile %q is gone", id)
	}
	return &saved, nil
}

// profileCountryNeedsMeasurement reports whether the profile can exit in
// a different country than its dialled endpoint. Aether tunnels land
// wherever the engine exits (a plain WARP profile without --exit-loc
// exits in the user's own country while dialing a US-annotated Cloudflare
// anycast address), and SNI-spoofing relays to an origin behind the front
// host. Endpoint GeoIP is meaningless for these; their flag comes only
// from a measured egress (connect probe or manual IP test).
func profileCountryNeedsMeasurement(p *Profile) bool {
	if p == nil {
		return false
	}
	if p.Protocol == "aether" && strings.TrimSpace(p.RawOutbound) == "" {
		return true
	}
	return p.Core.IsSpoof()
}

// profileCountryTarget returns the dial target signature used to detect
// that a profile now dials something else, so an old flag can be cleared.
// It covers Aether two-hop profiles whose dialed endpoints live in
// Aether.WiwOuter/WiwInner (normalizeAetherEndpoints clears Address) and
// CoreSpoof profiles, which dial the SNI tab's pinned endpoint first, then
// a non-placeholder address, and only then resolve the selected/profile
// SNI domain. The kind prefix makes a core/protocol switch count as a
// target change too. It is NOT a lookup host: see profileCountryHost.
func profileCountryTarget(p *Profile, settings Settings) string {
	if p == nil {
		return ""
	}
	if p.Protocol == "aether" && strings.TrimSpace(p.RawOutbound) == "" {
		host := strings.TrimSpace(p.Address)
		if host == "" {
			if host = aetherEndpointHost(p.Aether.WiwOuter); host == "" {
				host = aetherEndpointHost(p.Aether.WiwInner)
			}
		}
		// The exit rule picks the country the tunnel lands in, so changing
		// it invalidates a measured flag even when the dialled hop is the
		// same.
		return "aether:" + host + "|" + strings.TrimSpace(p.Aether.ExitLoc)
	}
	if p.Core.IsSpoof() {
		host := spoofPinIP(&settings)
		if host == "" {
			if h := strings.TrimSpace(p.Address); h != "" && !isLocalPlaceholderAddress(h) {
				host = h
			}
		}
		if host == "" {
			if sni := spoofPinSNI(&settings); sni != "" {
				host = sni
			} else if sni := normalizeFakeSNI(p.ServerName); sni != "" && !isLocalPlaceholderAddress(sni) {
				host = sni
			} else if h := normalizeFakeSNI(p.Host); h != "" && !isLocalPlaceholderAddress(h) {
				host = h
			}
		}
		return "spoof:" + host
	}
	return "direct:" + strings.TrimSpace(p.Address)
}

// profileCountryHost returns the host GeoIP may resolve to derive a
// profile's country flag at save/refresh time. Only ordinary profiles can
// trust the dialled endpoint's GeoIP record: Aether and SNI-spoofing
// profiles return "" because their flag is only set from a measured
// egress (profileCountryNeedsMeasurement).
func profileCountryHost(p *Profile, settings Settings) string {
	if p == nil || profileCountryNeedsMeasurement(p) {
		return ""
	}
	return strings.TrimSpace(p.Address)
}

// countryLookupProfile prepares a copy of p whose Address is the host the
// profile dials, so the GeoIP seam receives one canonical lookup field.
func countryLookupProfile(a *App, p Profile) (Profile, bool) {
	if a == nil || a.store == nil {
		return p, false
	}
	host := profileCountryHost(&p, a.store.GetSettings())
	if host == "" {
		return p, false
	}
	p.Address = host
	return p, true
}

// prepareProfileCountryForSave applies the save-time country policy: a
// changed dial target clears the old flag. Auto-detection then resolves
// the new country synchronously only for ordinary profiles; Aether and
// SNI-spoofing profiles stay unflagged until a measured connect or manual
// IP test. Returns whether the dial target changed.
func (a *App) prepareProfileCountryForSave(p *Profile, existing Profile, exists bool) bool {
	if a == nil || a.store == nil || p == nil {
		return false
	}
	settings := a.store.GetSettings()
	target := profileCountryTarget(p, settings)
	oldTarget := ""
	if exists {
		oldTarget = profileCountryTarget(&existing, settings)
	}
	targetChanged := !exists || oldTarget != target
	if targetChanged {
		p.CountryCode = ""
		p.CountryName = ""
		p.CountryAt = nil
		p.CountryProbeAt = nil
	}
	host := profileCountryHost(p, settings)
	if settings.GeoIPAutoDetect && host != "" && (targetChanged || p.CountryCode == "") {
		a.stampProfileCountry(p)
	}
	return targetChanged
}

// clearStaleProfileCountryAfterSave removes a stale flag and probe marker
// resurrected by store.SaveProfile's runtime merge when the dial target
// changed but the new country could not be resolved yet.
func (a *App) clearStaleProfileCountryAfterSave(saved *Profile, targetChanged, resolved bool) {
	if saved == nil || !targetChanged {
		return
	}
	changed := false
	if !resolved && saved.CountryCode != "" {
		a.store.UpdateProfileCountry(saved.ID, "", "", nil)
		changed = true
	}
	if saved.CountryProbeAt != nil {
		a.store.UpdateProfileCountryProbeAt(saved.ID, nil)
		changed = true
	}
	if changed {
		if err := a.store.Flush(); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("GeoIP: saving country clear failed: %v", err))
		}
	}
	if cur, ok := a.store.GetProfile(saved.ID); ok {
		*saved = cur
	}
}

// egressCountryProbe measures the current egress through the active local
// proxy. A variable so tests can inject a measurement without a live core;
// the default probe returns nil when no core is running or the probe fails.
var egressCountryProbe = (*App).probeActiveEgress

// connectEgressProbeTimeout bounds the best-effort egress probe run after
// a successful Connect (and the similar direct probe helper). A variable so
// tests can shrink it.
var connectEgressProbeTimeout = 6 * time.Second

// ipTestProbe performs the active-core IP test. A variable so tests can
// inject a measured result without a live core.
var ipTestProbe = func(a *App, p *Profile, settings Settings) (*IPTestResult, error) {
	return a.cores.IPTest(p, settings)
}

// probeActiveEgress queries the egress IP/country through the running
// core's local HTTP/mixed inbound. It returns nil (no error) when no core
// is running or the probe fails; callers treat a missing measurement as
// "unknown, keep the existing flag".
func (a *App) probeActiveEgress() *IPTestResult {
	if a == nil || a.cores == nil {
		return nil
	}
	if _, _, running := a.cores.Status(); !running {
		return nil
	}
	ports := a.ActiveProxyPorts()
	if ports.HTTP <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectEgressProbeTimeout)
	defer cancel()
	r, err := probeEgressIP(ctx, mixedProxyAddr(ports.HTTP))
	if err != nil {
		return nil
	}
	a.fillCountryName(r)
	return r
}

// stampMeasuredCountry persists the country of a measured egress result on
// the profile as runtime state and reports whether it changed the stored
// flag. The local GeoIP database is consulted first via the countryLookup
// seam (temp profile keyed by the egress IP) with the probe's API-reported
// country as fallback. force marks a measurement that must update the flag
// even when GeoIPAutoDetect is off (manual IP tests and opaque profile
// kinds such as Aether / SNI-spoofing); ordinary connect probes pass
// force=false and are already gated by the caller. Measurements always
// override an endpoint-derived flag; identical code+name with a timestamp
// skip the write.
func (a *App) stampMeasuredCountry(profileID string, r *IPTestResult, force bool) bool {
	if a == nil || a.store == nil || r == nil || strings.TrimSpace(profileID) == "" {
		return false
	}
	if !force && !a.store.GetSettings().GeoIPAutoDetect {
		return false
	}
	ip := strings.TrimSpace(r.IP)
	code := strings.ToUpper(strings.TrimSpace(r.CC))
	name := strings.TrimSpace(r.Country)
	if ip != "" {
		var lookupP Profile
		lookupP.Address = ip
		updated, err := countryLookup(a, &lookupP)
		if err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("GeoIP detect failed for egress %s: %v", ip, err))
		} else if updated && lookupP.CountryCode != "" {
			code, name = lookupP.CountryCode, lookupP.CountryName
		}
	}
	if !validCountryCode(code) {
		code = ""
	}
	if code == "" && name == "" {
		return false
	}
	p, ok := a.store.GetProfile(profileID)
	if !ok {
		return false
	}
	if p.CountryCode == code && p.CountryName == name && p.CountryAt != nil {
		return false
	}
	now := time.Now()
	if !a.store.UpdateProfileCountry(p.ID, code, name, &now) {
		return false
	}
	if err := a.store.Flush(); err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("GeoIP: saving country for %q failed: %v", p.Name, err))
	}
	a.emitEvent("nekogo:profiles-changed", map[string]any{
		"id": p.ID, "countryCode": code, "countryName": name,
	})
	return true
}

// detectCountryForProfile looks up the profile's dialed host and stamps
// the country fields on p. Returns true when anything changed (caller
// persists). Only hard DB read failures are errors; everything else
// degrades.
func (a *App) detectCountryForProfile(p *Profile) (bool, error) {
	if p == nil || a == nil || a.geo == nil {
		return false, nil
	}
	host := profileCountryHost(p, a.store.GetSettings())
	if host == "" {
		return false, nil
	}
	code, name, err := a.geo.Lookup(host)
	if err != nil {
		return false, err
	}
	if code == "" {
		return false, nil
	}
	if p.CountryCode == code && p.CountryName == name {
		return false, nil
	}
	p.CountryCode = code
	p.CountryName = name
	now := time.Now()
	p.CountryAt = &now
	return true, nil
}

// stampProfileCountry resolves the profile's dialed host and fills the
// country fields on p synchronously. Add/edit paths call it before saving
// so the profile comes back with its flag already set instead of relying
// on a later background refresh. Missing DBs, private/loopback addresses
// and DNS failures degrade to an empty country and never fail the save.
func (a *App) stampProfileCountry(p *Profile) {
	if p == nil || a == nil || a.store == nil || !a.store.GetSettings().GeoIPAutoDetect {
		return
	}
	lookupP, ok := countryLookupProfile(a, *p)
	if !ok {
		return
	}
	updated, err := countryLookup(a, &lookupP)
	if err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("GeoIP detect failed for %q: %v", p.Name, err))
		return
	}
	if updated {
		p.CountryCode = lookupP.CountryCode
		p.CountryName = lookupP.CountryName
		p.CountryAt = lookupP.CountryAt
		if p.CountryAt == nil {
			now := time.Now()
			p.CountryAt = &now
		}
	}
}

// importCountryTimeout caps how long adding configs waits for country
// lookups, so importing many unreachable hostnames cannot stall forever.
// A variable so tests can shrink it.
var importCountryTimeout = 10 * time.Second

// stampProfileCountries resolves and stamps countries on profiles that are
// about to be added by a batch import. Lookups run through a bounded worker
// pool; whatever does not finish within importCountryTimeout is left
// unflagged (the manual "Refresh countries" action can retry it later).
// Workers never touch the profiles slice: the caller applies results, so
// an abandoned lookup cannot race the batch save.
func (a *App) stampProfileCountries(profiles []Profile) {
	if len(profiles) == 0 {
		return
	}
	// Aether and SNI-spoofing imports start unflagged: they exit where the
	// tunnel/origin lands, not at the dialled endpoint, so only a measured
	// connect probe or manual IP test may assign their flag.
	for i := range profiles {
		if profileCountryNeedsMeasurement(&profiles[i]) {
			profiles[i].CountryCode = ""
			profiles[i].CountryName = ""
			profiles[i].CountryAt = nil
		}
	}
	settings := a.store.GetSettings()
	if !settings.GeoIPAutoDetect {
		return
	}
	type countryResult struct {
		index int
		code  string
		name  string
		err   error
	}
	const workers = 10
	ctx, cancel := context.WithTimeout(context.Background(), importCountryTimeout)
	defer cancel()
	lookup := countryLookup // capture the seam before spawning workers
	sem := make(chan struct{}, workers)
	results := make(chan countryResult, len(profiles))
	pending := 0
	for i := range profiles {
		// Ordinary profiles derive their flag from their dialled server
		// address; opaque kinds return "" here and were left unflagged above.
		host := profileCountryHost(&profiles[i], settings)
		if host == "" {
			continue
		}
		pending++
		go func(index int, host string) {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			var tmp Profile
			tmp.Address = host
			updated, err := lookup(a, &tmp)
			r := countryResult{index: index, err: err}
			if updated {
				r.code, r.name = tmp.CountryCode, tmp.CountryName
			}
			// Buffered for every profile, so workers that finish after the
			// caller timed out never block.
			results <- r
		}(i, host)
	}
	for pending > 0 {
		select {
		case r := <-results:
			pending--
			if r.err != nil {
				a.emitLog("gui", "error", fmt.Sprintf("GeoIP detect failed for %q: %v", profiles[r.index].Name, r.err))
				continue
			}
			if r.code == "" {
				continue
			}
			now := time.Now()
			profiles[r.index].CountryCode = r.code
			profiles[r.index].CountryName = r.name
			profiles[r.index].CountryAt = &now
		case <-ctx.Done():
			a.emitLog("gui", "warn", fmt.Sprintf("GeoIP: timed out resolving %d profile(s); use Refresh countries to retry", pending))
			return
		}
	}
}

// refreshCountriesBackground runs a full refresh off the RPC path and
// logs the summary (fire-and-forget contract: never block a save/import).
func (a *App) refreshCountriesBackground(trigger string) {
	res, err := a.RefreshAllCountries()
	if err != nil {
		a.emitLog("gui", "error", fmt.Sprintf("GeoIP refresh (%s) failed: %v", trigger, err))
		return
	}
	a.emitLog("gui", "info", fmt.Sprintf("GeoIP refresh (%s): %d updated, %d skipped, %d failed",
		trigger, res.Updated, res.Skipped, res.Failed))
}

// launchCountryRefresh starts a tracked background refresh. Add happens
// before the go statement so waitCountryRefresh (Shutdown / tests) can
// never miss a goroutine that is about to write config.json. A refresh
// that has not begun by the time shutdown starts is skipped, so the
// drain never waits on a fresh run.
func (a *App) launchCountryRefresh(trigger string) {
	a.refreshWG.Add(1)
	go func() {
		defer a.refreshWG.Done()
		if a.isQuitting() {
			return
		}
		a.refreshCountriesBackground(trigger)
	}()
}

// isQuitting reports whether Shutdown has begun.
func (a *App) isQuitting() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.quitting
}

// waitCountryRefresh cancels any in-flight refresh and blocks until every
// background refresh goroutine has returned, so no SaveFile outlives the
// caller. Used by Shutdown and by tests before tearing down their store.
func (a *App) waitCountryRefresh() {
	a.CancelRefreshCountries()
	a.refreshWG.Wait()
}

// countryLookup resolves and stamps one profile's country fields. It is
// a variable (not a direct method call) so tests can inject a slow fake
// to prove cancellation aborts the save (BUG-024).
var countryLookup = (*App).detectCountryForProfile

// refreshOneCountry resolves and persists one profile's country,
// honoring ctx (BUG-024): the resolution runs in a goroutine selected
// against ctx, and the SaveProfile is skipped when ctx ends first — a
// cancelled/timeout lookup is reported as an error, never counted as a
// success, and never written stale after the caller gave up.
func (a *App) refreshOneCountry(ctx context.Context, p Profile) (updated bool, code string, err error) {
	cur, ok := a.store.GetProfile(p.ID)
	if !ok {
		return false, "", fmt.Errorf("profile %q vanished", p.ID)
	}
	// Opaque kinds (Aether / SNI-spoofing) are never endpoint-detected:
	// skip them without invoking the lookup seam.
	if profileCountryHost(&cur, a.store.GetSettings()) == "" {
		return false, "", nil
	}
	type res struct {
		updated bool
		err     error
	}
	rch := make(chan res, 1)
	// Capture the seam before spawning: the lookup goroutine may
	// outlive this call (cancel/timeout abandons it via ctx while it
	// still runs), and reading the package var inside it would race
	// a test restoring the seam after the run (BUG-RACE-001).
	lookup := countryLookup
	go func() {
		u, e := lookup(a, &cur)
		rch <- res{u, e}
	}()
	var upd bool
	select {
	case r := <-rch:
		if r.err != nil {
			return false, "", r.err
		}
		upd = r.updated
	case <-ctx.Done():
		return false, "", ctx.Err()
	}
	if !upd {
		return false, "", nil
	}
	// Re-check before persisting: the lookup may have finished just as
	// ctx ended; saving now would resurrect a row the caller timed out.
	select {
	case <-ctx.Done():
		return false, "", ctx.Err()
	default:
	}
	// In-memory only: the batch writes the file ONCE when the whole
	// refresh is done (see RefreshAllCountries). Writing per profile
	// re-marshalled and rewrote the whole config for every profile.
	// Only the country fields are written back — [cur] was read before a
	// lookup that can take seconds, so a full-struct write here would
	// revert whatever the user saved in between (BUG-043).
	a.store.UpdateProfileCountry(cur.ID, cur.CountryCode, cur.CountryName, cur.CountryAt)
	return true, cur.CountryCode, nil
}

// refreshTotalTimeout caps one RefreshAllCountries run wall-clock
// (integration BUG-003): per-profile 5s over a 10-worker pool is
// N*5s/10 unbounded (minutes for hundreds of profiles). A variable
// (not a const) so tests can shrink it.
var refreshTotalTimeout = 60 * time.Second

// RefreshProgress is the live RefreshAllCountries state polled by the
// UI while a run is in flight (integration BUG-003).
type RefreshProgress struct {
	Done    int  `json:"done"`
	Total   int  `json:"total"`
	Running bool `json:"running"`
}

// RefreshAllCountries re-detects every profile with a worker pool capped
// at 10 and a 5s per-profile timeout, under a 60s TOTAL deadline and a
// run registered for CancelRefreshCountries (integration BUG-003). The
// caller waits; use refreshCountriesBackground from save/import paths.
// A second call while one runs fails fast instead of piling up.
func (a *App) RefreshAllCountries() (*CountryRefreshResult, error) {
	a.refreshMu.Lock()
	if a.refreshCancel != nil {
		a.refreshMu.Unlock()
		return nil, fmt.Errorf("refresh already running")
	}
	total, cancel := context.WithTimeout(context.Background(), refreshTotalTimeout)
	a.refreshCancel = cancel
	a.refreshRun++
	myRun := a.refreshRun
	a.refreshMu.Unlock()
	defer func() {
		cancel()
		a.refreshMu.Lock()
		// Only our own registration: CancelRefreshCountries frees the slot
		// immediately so the UI can start a newer run while this one still
		// drains, and clearing that newer registration would leave the
		// progress readout blind, Cancel a no-op, and let the
		// already-running guard below admit stacked runs.
		if a.refreshRun == myRun {
			a.refreshCancel = nil
		}
		a.refreshMu.Unlock()
	}()
	profiles := a.store.ListProfiles()
	a.refreshTotal.Store(int64(len(profiles)))
	a.refreshDone.Store(0)
	res := &CountryRefreshResult{}
	var mu sync.Mutex
	sem := make(chan struct{}, 10)
	var wg sync.WaitGroup
	for _, p := range profiles {
		p := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer a.refreshDone.Add(1)
			sem <- struct{}{}
			defer func() { <-sem }()
			// Per-profile budget derives from the total scope, so the
			// 60s cap (or a Cancel) cascades into every worker instead
			// of each one lingering its own 5s afterwards.
			ctx, cancel := context.WithTimeout(total, 5*time.Second)
			defer cancel()
			updated, code, err := a.refreshOneCountry(ctx, p)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
					res.Failed++
					if len(res.Errors) < 20 {
						res.Errors = append(res.Errors, fmt.Sprintf("%s: lookup timed out", p.Name))
					}
					a.emitLog("gui", "warn", fmt.Sprintf("GeoIP: %q timed out", p.Name))
					return
				}
				res.Failed++
				if len(res.Errors) < 20 {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", p.Name, err))
				}
				a.emitLog("gui", "warn", fmt.Sprintf("GeoIP: %q failed: %v", p.Name, err))
				return
			}
			if updated {
				res.Updated++
				a.emitLog("gui", "info", fmt.Sprintf("GeoIP: %q -> %s", p.Name, code))
				return
			}
			res.Skipped++
		}()
	}
	wg.Wait()
	// Country stamps are runtime state; flush the sidecar once for the
	// whole batch without rewriting the durable profile document.
	if res.Updated > 0 {
		if err := a.store.Flush(); err != nil {
			a.emitLog("gui", "error", fmt.Sprintf("GeoIP: saving country results failed: %v", err))
		}
	}
	if total.Err() != nil && res.Updated+res.Skipped+res.Failed < len(profiles) {
		a.emitLog("gui", "warn", "GeoIP refresh hit the total deadline; rerun to cover the rest")
	}
	a.emitLog("gui", "info", fmt.Sprintf("GeoIP refresh done: %d updated, %d skipped, %d failed",
		res.Updated, res.Skipped, res.Failed))
	// Ordinary profiles were just refreshed; opaque kinds get a fresh
	// measured-egress pass through the sequential background worker.
	a.kickCountryMeasurementAll(true)
	return res, nil
}

// RefreshCountriesProgress reports live RefreshAllCountries progress
// for the UI's "N/M" readout. Bound for both Refresh buttons.
func (a *App) RefreshCountriesProgress() RefreshProgress {
	a.refreshMu.Lock()
	running := a.refreshCancel != nil
	a.refreshMu.Unlock()
	return RefreshProgress{
		Done:    int(a.refreshDone.Load()),
		Total:   int(a.refreshTotal.Load()),
		Running: running,
	}
}

// CancelRefreshCountries aborts the in-flight RefreshAllCountries, if
// any. Bound for the Refresh buttons' Cancel action. Reports whether
// anything was actually cancelled.
func (a *App) CancelRefreshCountries() bool {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if a.refreshCancel == nil {
		return false
	}
	a.refreshCancel()
	a.refreshCancel = nil
	return true
}

// ClearCountries wipes CountryCode/Name/At for all profiles.
func (a *App) ClearCountries() error {
	changed := 0
	for _, p := range a.store.ListProfiles() {
		if p.CountryCode == "" && p.CountryName == "" && p.CountryAt == nil {
			continue
		}
		// Runtime fields only, so a concurrent durable edit is not
		// reverted (BUG-043).
		a.store.UpdateProfileCountry(p.ID, "", "", nil)
		changed++
	}
	// One sidecar write for the whole batch (only when something changed).
	if changed > 0 {
		if err := a.store.Flush(); err != nil {
			return err
		}
	}
	a.emitLog("gui", "info", "GeoIP: cleared all countries")
	return nil
}

// GeoIPStatus returns DB availability + path for the UI.
func (a *App) GeoIPStatus() (*GeoIPStatus, error) {
	st := &GeoIPStatus{Available: a.geo.Available(), Path: a.geo.DBPath()}
	if err := a.geo.LastErr(); err != nil && !st.Available {
		st.Error = err.Error()
	}
	return st, nil
}

// RecentLogs returns the last n non-pinned buffered log lines plus every
// pinned connection summary, in chronological order. n <= 0 returns the
// whole buffer.
func (a *App) RecentLogs(n int) []LogEntry {
	a.logMu.RLock()
	defer a.logMu.RUnlock()
	if n <= 0 {
		out := make([]LogEntry, len(a.logBuf))
		copy(out, a.logBuf)
		return out
	}
	unpinned := 0
	for _, e := range a.logBuf {
		if !e.Pinned {
			unpinned++
		}
	}
	skip := unpinned - n
	if skip < 0 {
		skip = 0
	}
	out := make([]LogEntry, 0, n)
	for _, e := range a.logBuf {
		if !e.Pinned {
			if skip > 0 {
				skip--
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// AppVersion returns the GUI version.
func (a *App) AppVersion() string { return appVersionValue() }

// OpenURL opens an http(s) URL in the OS default browser.
// The Wails3 runtime handles platform differences.
func (a *App) OpenURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("refusing to open non-http(s) URL: %q", raw)
	}
	return a.browserOpen(raw)
}

// browserOpen opens a URL via the Wails3 BrowserManager
// (application.App.Browser.OpenURL -> internal/browser, which uses
// rundll32 url.dll on Windows, open on darwin, xdg-open elsewhere).
// Falls back to the equivalent OS command when the Wails handle is nil
// (e.g. unit tests that construct App without main.go wiring).
func (a *App) browserOpen(raw string) error {
	a.mu.Lock()
	w := a.wailsApp
	a.mu.Unlock()
	if w != nil && w.Browser != nil {
		return w.Browser.OpenURL(raw)
	}
	return openURLFallback(raw)
}

// openURLFallback launches the OS default browser without the Wails runtime.
// It is a variable (not a plain func) so tests can spy on it and prove
// the updater never auto-opens downloads (BUG-010).
var openURLFallback = func(raw string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", raw)
	case "darwin":
		cmd = exec.Command("open", raw)
	default:
		cmd = exec.Command("xdg-open", raw)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() //nolint:errcheck
	return nil
}

// versionCache is a single-entry version cache keyed on the binary path
// it was read from (P3-15).
type versionCache struct {
	mu      sync.Mutex
	path    string
	version string
}

// --- About diagnostics ---

// CoreVersion runs "<resolved nekogo_core path> sing-box version" and
// returns the first non-empty stdout line ("" on any error). Only
// non-empty results are cached per resolved core path (BUG-015: a
// transient failure retries on the next call); changing corePath in
// Settings invalidates it. The "sing-box" subcommand is required: a bare
// "version" arg would fall through to the core-server path when
// InTheNameOf is set.
func (a *App) CoreVersion() string {
	p := a.singbox.getCorePath()
	a.coreVer.mu.Lock()
	if a.coreVer.path != p {
		a.coreVer.version = ""
		a.coreVer.path = p
	}
	cached := a.coreVer.version
	a.coreVer.mu.Unlock()
	if cached != "" {
		return cached
	}
	bin, err := a.singbox.resolveCore()
	if err != nil {
		return ""
	}
	v := runVersionQuery(bin, "sing-box", "version")
	// BUG-015: only cache successful lookups — a transient "" (busy
	// binary, timeout) must not poison the cache; the next call retries.
	a.coreVer.mu.Lock()
	if v != "" {
		a.coreVer.version = v
	}
	a.coreVer.path = p
	a.coreVer.mu.Unlock()
	return v
}

// UpstreamSingBoxVersion runs the official sing-box.exe "version"
// command, cached per resolved path like CoreVersion (transient ""
// never cached, next call retries). Empty when no upstream binary is
// installed — the official CLI is optional, only CoreEngine=upstream
// needs it.
func (a *App) UpstreamSingBoxVersion() string {
	if a.upstreamMgr == nil || a.store == nil {
		return ""
	}
	bin, err := a.upstreamMgr.resolveUpstreamCore(a.store.GetSettings())
	if err != nil {
		return ""
	}
	a.upstreamVer.mu.Lock()
	if a.upstreamVer.path != bin {
		a.upstreamVer.version = ""
		a.upstreamVer.path = bin
	}
	cached := a.upstreamVer.version
	a.upstreamVer.mu.Unlock()
	if cached != "" {
		return cached
	}
	v := runVersionQuery(bin, "version")
	a.upstreamVer.mu.Lock()
	if v != "" {
		a.upstreamVer.version = v
	}
	a.upstreamVer.path = bin
	a.upstreamVer.mu.Unlock()
	return v
}

// XrayVersion runs "<resolved xray path> version" and returns the first
// non-empty stdout line, cached per resolved path like CoreVersion
// (transient "" never cached, next call retries).
func (a *App) XrayVersion() string {
	p := a.xray.getXrayPath()
	a.xrayVer.mu.Lock()
	if a.xrayVer.path != p {
		a.xrayVer.version = ""
		a.xrayVer.path = p
	}
	cached := a.xrayVer.version
	a.xrayVer.mu.Unlock()
	if cached != "" {
		return cached
	}
	bin, err := a.xray.resolveXray()
	if err != nil {
		return ""
	}
	v := runVersionQuery(bin, "version")
	// BUG-015: same no-poison rule as CoreVersion.
	a.xrayVer.mu.Lock()
	if v != "" {
		a.xrayVer.version = v
	}
	a.xrayVer.path = p
	a.xrayVer.mu.Unlock()
	return v
}

// MihomoVersion runs "<resolved mihomo path> -v" and returns the first
// non-empty stdout line, cached per resolved path like the other cores
// (a transient "" is never cached, so the next call retries). Measured
// on v1.19.33: -v prints "Mihomo Meta v1.19.33 windows amd64 with
// go1.26.10 …" on STDOUT and exits 0, leaving stderr empty. The cache
// keys on the resolved binary, not settings.MihomoPath, because that
// override may name a directory.
func (a *App) MihomoVersion() string {
	if a.store == nil {
		return ""
	}
	bin, err := resolveMihomo(a.store.GetSettings())
	if err != nil {
		return ""
	}
	a.mihomoVer.mu.Lock()
	if a.mihomoVer.path != bin {
		a.mihomoVer.version = ""
		a.mihomoVer.path = bin
	}
	cached := a.mihomoVer.version
	a.mihomoVer.mu.Unlock()
	if cached != "" {
		return cached
	}
	v := runVersionQuery(bin, "-v")
	a.mihomoVer.mu.Lock()
	if v != "" {
		a.mihomoVer.version = v
	}
	a.mihomoVer.path = bin
	a.mihomoVer.mu.Unlock()
	return v
}

// AetherVersion runs "<resolved aether path> -v" and returns the first
// non-empty stdout line, cached per resolved path like the other cores
// (a transient "" is never cached, so the next call retries). aether.exe
// is the binary that carries Tor — arti is linked into it — and Psiphon,
// so this is the answer to "is Tor here, and which one": measured on
// 2.3.0, -v prints "aether 2.3.0" on stdout and exits 0. Empty when no
// aether.exe resolves; the engine is optional and only the Aether
// profiles and the two exit chains need it.
func (a *App) AetherVersion() string {
	if a.aetherMgr == nil || a.store == nil {
		return ""
	}
	bin, err := a.aetherMgr.resolveAetherExe(a.store.GetSettings())
	if err != nil {
		return ""
	}
	a.aetherVer.mu.Lock()
	if a.aetherVer.path != bin {
		a.aetherVer.version = ""
		a.aetherVer.path = bin
	}
	cached := a.aetherVer.version
	a.aetherVer.mu.Unlock()
	if cached != "" {
		return cached
	}
	// exeVersionQuery rather than runVersionQuery: the same stub the
	// updater's smoke verify uses, so this row is testable without a
	// binary that answers.
	v := exeVersionQuery(bin, "-v")
	a.aetherVer.mu.Lock()
	if v != "" {
		a.aetherVer.version = v
	}
	a.aetherVer.path = bin
	a.aetherVer.mu.Unlock()
	return v
}

// RuntimeInfo reports the GUI process platform for the About diagnostics
// card. The cores report their own versions above, and the GUI's Go
// toolchain is not one a user can act on, so it is not reported.
func (a *App) RuntimeInfo() map[string]string {
	return map[string]string{"goos": runtime.GOOS, "goarch": runtime.GOARCH}
}

// versionQueryTimeout bounds one engine banner probe. Deliberately
// generous: a cold first spawn of an 80 MB core behind a real-time
// scanner was measured at ~7 s, and the old 3 s cap turned every such row
// into "unknown" (the About card runs all probes at once).
const versionQueryTimeout = 12 * time.Second

// versionQueryDrain is how long Wait waits for the output pipes after the
// process is gone. A console child spawned by this GUI-subsystem exe can
// leave the write end of stdout open after it exits, so Output() sat on
// the pipe until the context killed a process that was already done and
// every version read back empty. WaitDelay closes the pipes once the
// process has exited, returning the banner that was already written.
const versionQueryDrain = 2 * time.Second

// runVersionQuery runs bin with args, kills it after versionQueryTimeout,
// and parses the first non-empty stdout line. Returns "" on failure
// (callers show "unknown"). Stdout only: nekogo_core logs to stderr on
// every launch.
func runVersionQuery(bin string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), versionQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	setHideWindow(cmd)
	cmd.WaitDelay = versionQueryDrain
	out, err := cmd.Output()
	if ctx.Err() != nil {
		log.Printf("[versions] %s %v timed out after %s", filepath.Base(bin), args, versionQueryTimeout)
		return ""
	}
	if line := firstNonEmptyLine(out); line != "" {
		// Some cores print the banner and then exit non-zero; the line is
		// still the answer. A truncated line cannot reach here: a probe
		// that ran out of time is rejected above.
		return line
	}
	if err != nil {
		log.Printf("[versions] %s %v: %v", filepath.Base(bin), args, err)
	}
	return ""
}

// firstNonEmptyLine returns the first trimmed non-empty line of out.
func firstNonEmptyLine(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return s
		}
	}
	return ""
}

// OpenConfigFolder opens the directory holding config.json in Explorer
// (Windows) or the OS default file handler elsewhere.
func (a *App) OpenConfigFolder() error {
	dir := a.store.Dir()
	if dir == "" {
		return fmt.Errorf("config directory unknown")
	}
	if runtime.GOOS == "windows" {
		return exec.Command("explorer", dir).Start()
	}
	return openURLFallback(dir)
}

// ShouldHideOnClose is the single source of truth for the window-X
// decision: true means hide to tray instead of quitting. Read fresh on
// every close (ConfigStore is mutex-guarded) so a Settings toggle takes
// effect immediately without an app restart.
func (a *App) ShouldHideOnClose() bool {
	return a.store.GetSettings().CloseToTray
}

// DebugWindowClose is a DEBUG-ONLY test hook that runs the same close
// decision branch the OS close event runs, without sending WM_CLOSE.
// Returns "hide" or "quit".
func (a *App) DebugWindowClose() string {
	if a.ShouldHideOnClose() {
		return "hide"
	}
	return "quit"
}

// SetCloseToTray persists the setting and applies the tray visibility
// change immediately: Show on an existing tray, Hide likewise, or a
// full rebuild (identical menu+callbacks via trayBuilder) when the
// tray was never created because the app launched with false.
func (a *App) SetCloseToTray(enabled bool) error {
	// BUG-043: single-field atomic RMW on the store so a concurrent
	// subscription add/touch cannot be clobbered by a stale full-struct
	// copy-modify-SaveSettings.
	if err := a.store.SetCloseToTray(enabled); err != nil {
		return err
	}
	a.mu.Lock()
	t := a.tray
	builder := a.trayBuilder
	a.mu.Unlock()
	if enabled {
		if t == nil {
			if builder == nil {
				return nil
			}
			t = builder()
			a.mu.Lock()
			a.tray = t
			a.mu.Unlock()
			a.emitLog("tray", "info", "[tray] re-enabled after closeToTray=true")
		} else {
			t.Show()
		}
		a.emitLog("tray", "info", "[tray] SetCloseToTray(true) -> showing")
	} else {
		if t == nil {
			return nil
		}
		t.Hide()
		a.emitLog("tray", "info", "[tray] SetCloseToTray(false) -> hiding")
	}
	return nil
}

// revertSystemProxyOnExit undoes the OS proxy when this process is going
// away or the core died underneath it. Ownership is wider than the auto
// path: a proxy the user turned on by hand is ours too, and once the
// core is gone its port is closed — leaving the switch installed breaks
// every browser until NekoGo happens to start again, because
// cleanupStaleSysproxy only runs at startup. Disconnect keeps the
// opposite contract: the app is alive and a reconnect is coming, so a
// manual proxy stays where the user left it.
func (a *App) revertSystemProxyOnExit(reason string) {
	if !a.getAutoProxy() && !sysproxyOwned() {
		return
	}
	if err := a.ClearSystemProxy(); err != nil {
		a.emitLog("gui", "warn", fmt.Sprintf("system proxy revert on %s failed: %v", reason, err))
		return
	}
	a.setAutoProxy(false)
	a.emitLog("gui", "info", fmt.Sprintf("system proxy reverted on %s", reason))
}

// Shutdown stops cores; called on app exit. A background GeoIP refresh
// is cancelled and drained first so no SaveFile writes config.json after
// exit. A leftover system-DNS override is restored best-effort next
// (BUG-009: quitting with system DNS applied must not leave it
// installed); the system proxy is restored the same way whenever this
// session owns it, auto-enabled or manual — quitting takes the listener
// with it. Failures are ignored so shutdown never blocks. cores.Stop
// aborts any in-flight Start via the epoch instead of blocking on its
// probe.
func (a *App) Shutdown() {
	a.mu.Lock()
	if a.quitting {
		a.mu.Unlock()
		return
	}
	a.quitting = true
	a.mu.Unlock()
	a.invalidateConnect()
	a.StopAetherScheduler()
	a.StopSNIScheduler()
	a.StopCountryMeasurementWorker()
	a.waitCountryRefresh()
	if err := a.store.Flush(); err != nil {
		a.emitLog("gui", "warn", fmt.Sprintf("config state flush on shutdown failed: %v", err))
	}
	a.revertSystemProxyOnExit("shutdown")
	_ = a.cores.SetSystemDNS(true)
	_ = a.cores.Stop()
}

// --- Advanced Mode Phase E: core config section editors ---
//
// The core reads its config from the files the managers render.
// Phase E lets the Settings -> Advanced tab edit four sections of
// that rendered config (route rules, DNS rules, inbound, experimental)
// as JSON. Overrides live in Settings.CoreOverrides (app-wide, keyed
// by section name); the managers merge the matching entry into the
// rendered config before writing it, so the core server's own schema
// is never touched from here.

// coreConfigSections are the valid Phase E section names.
var coreConfigSections = []string{"route", "dns", "inbound", "experimental"}

// validCoreSection reports whether section names a Phase E section.
func validCoreSection(section string) bool {
	for _, s := range coreConfigSections {
		if s == section {
			return true
		}
	}
	return false
}

// sectionConfigKey maps a Phase E section to the rendered config key
// for the given core. Experimental is sing-box-only: on xray it
// reports ok=false and callers must refuse with a clear error.
func sectionConfigKey(section string, xray bool) (string, bool) {
	switch section {
	case "route":
		if xray {
			return "routing", true
		}
		return "route", true
	case "dns":
		return "dns", true
	case "inbound":
		return "inbounds", true
	case "experimental":
		if xray {
			return "", false
		}
		return "experimental", true
	}
	return "", false
}

// validateCoreSectionJSON parses text and applies the light schema
// check shared with the frontend Validate button: inbound must be a
// JSON array (it renders as "inbounds": [...]), every other section a
// JSON object.
func validateCoreSectionJSON(section, text string) (any, error) {
	t := strings.TrimSpace(text)
	if t == "" {
		return nil, fmt.Errorf("empty JSON")
	}
	var v any
	if err := json.Unmarshal([]byte(t), &v); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if section == "inbound" {
		if _, ok := v.([]any); !ok {
			return nil, fmt.Errorf("inbound must be a JSON array")
		}
		return v, nil
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, fmt.Errorf("%s must be a JSON object", section)
	}
	return v, nil
}

// mergeCoreOverrides decodes stored overrides into the rendered config
// map. Unknown section names (hand-edited config only — Set validates)
// and sing-box-only sections on xray are skipped; corrupt entries fail
// fast so Connect never starts on half-merged config. The full raw
// override (CoreOverrides["*"], Phase G) is NOT merged here — the
// builders check it first and let it replace the whole config.
func mergeCoreOverrides(cfg map[string]any, overrides map[string]json.RawMessage, xray bool) error {
	for sec, raw := range overrides {
		if sec == rawOverrideKey {
			continue
		}
		key, ok := sectionConfigKey(sec, xray)
		if !ok {
			continue
		}
		t := strings.TrimSpace(string(raw))
		if t == "" {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(t), &v); err != nil {
			return fmt.Errorf("coreOverrides[%q]: %w", sec, err)
		}
		// An override holding nothing carries no intent, and applying it
		// would delete the rendered section. For dns in TUN mode that is
		// fatal rather than cosmetic: every query is hijacked into
		// sing-box, so the rendered block is the tunnel's only resolver,
		// and a stored {} left lookups to fall back to the local
		// resolver — which on a filtering network answers blocked names
		// with the interceptor's address.
		if isEmptyOverride(v) {
			continue
		}
		cfg[key] = v
	}
	return nil
}

// isEmptyOverride reports whether a decoded section override holds
// nothing: an empty object for route/dns/experimental, an empty array for
// inbound. Such a value cannot express a setting, so the only effect of
// applying it is deleting what the renderer produced.
func isEmptyOverride(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	}
	return false
}

// rawOverrideKey is the CoreOverrides key holding the Phase G full raw
// config. Storage choice (documented per the Phase G prompt): the blob
// lives in CoreOverrides["*"] rather than a dedicated Profile field
// because Phase E overrides are app-wide — a per-profile field would
// create two override scopes with ambiguous merge order, while one map
// keeps a single scope and deterministic precedence (raw wins).
const rawOverrideKey = "*"

// rawCoreOverride decodes the full-config override when present.
// Returns ok=false when absent/blank; corrupt entries are an error.
func rawCoreOverride(overrides map[string]json.RawMessage) (map[string]any, bool, error) {
	raw, ok := overrides[rawOverrideKey]
	if !ok || strings.TrimSpace(string(raw)) == "" {
		return nil, false, nil
	}
	var full map[string]any
	if err := json.Unmarshal(raw, &full); err != nil {
		return nil, false, fmt.Errorf("coreOverrides[%q]: %w", rawOverrideKey, err)
	}
	// JSON null decodes WITHOUT an error into a nil map, and {} carries no
	// sections either: either one would replace the whole config with a
	// document no engine can start. Treat them as "no override" so a
	// profile already holding one falls back to the rendered default.
	if len(full) == 0 {
		return nil, false, nil
	}
	return full, true, nil
}

// resolveConfigTarget picks the effective profile and core the config
// editors follow: the live connection when running, otherwise the preferred
// core for the stored active profile (else the first profile).
func (a *App) resolveConfigTarget() (*Profile, Settings, error) {
	settings := a.store.GetSettings()
	if core, id, running := a.cores.Status(); running {
		if p, ok := a.store.GetProfile(id); ok {
			switch core {
			case CoreXray.String():
				p.Core = CoreXray
			case CoreMihomo.String():
				p.Core = CoreMihomo
			case CoreSingBox.String():
				p.Core = CoreSingBox
			}
			return &p, settings, nil
		}
	}
	var p Profile
	found := false
	if id := settings.ActiveProfileID; id != "" {
		p, found = a.store.GetProfile(id)
	}
	if !found {
		if all := a.store.ListProfiles(); len(all) > 0 {
			p, found = all[0], true
		}
	}
	if !found {
		return nil, settings, nil
	}
	choice, err := resolveProfileCore(&p, settings)
	if err != nil {
		return nil, settings, err
	}
	return &choice.Profile, settings, nil
}

// defaultConfigSection renders the manager default for one section
// (no override applied) and pretty-prints it. Absent keys (e.g. no
// "dns" block in the minimal config) yield "{}" as a starting point.
func defaultConfigSection(p *Profile, settings Settings, section string, xray bool) (string, error) {
	key, ok := sectionConfigKey(section, xray)
	if !ok {
		return "", fmt.Errorf("section %q requires the sing-box core", section)
	}
	var raw string
	var err error
	if xray {
		addr := settings.XrayAPIAddress
		if addr == "" {
			addr = "127.0.0.1:10085"
		}
		raw, err = BuildXrayConfig(p, settings, addr)
	} else {
		raw, err = BuildSingBoxConfig(p, settings)
	}
	if err != nil {
		return "", err
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return "", fmt.Errorf("render default: %w", err)
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return "{}", nil
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", fmt.Errorf("render default: %w", err)
	}
	return string(out), nil
}

// GetCoreConfigSection returns the current JSON for a named section
// ("route", "dns", "inbound", "experimental") of the active core's
// config: the stored override when present, else the manager default.
func (a *App) GetCoreConfigSection(section string) (string, error) {
	if !validCoreSection(section) {
		return "", fmt.Errorf("unknown section %q (want route|dns|inbound|experimental)", section)
	}
	p, settings, err := a.resolveConfigTarget()
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", fmt.Errorf("no profiles: add a profile first")
	}
	if p.Core.IsMihomo() {
		return "", fmt.Errorf("%s", mihomoConfigEditorMessage)
	}
	xray := p.Core.IsXray()
	key, ok := sectionConfigKey(section, xray)
	if !ok {
		return "", fmt.Errorf("section %q requires the sing-box core", section)
	}
	// Phase G precedence: a stored raw override is authoritative, so
	// section editors slice it out of the raw blob (a stale per-section
	// entry underneath is ignored, never merged on top).
	if full, ok, err := rawCoreOverride(settings.CoreOverrides); err != nil {
		return "", fmt.Errorf("stored raw override is invalid (reset it): %w", err)
	} else if ok {
		v, present := full[key]
		if !present || v == nil {
			return "{}", nil
		}
		out, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return "", fmt.Errorf("stored raw override: %w", err)
		}
		return string(out), nil
	}
	if raw, ok := settings.CoreOverrides[section]; ok {
		t := strings.TrimSpace(string(raw))
		if t != "" {
			v, err := validateCoreSectionJSON(section, t)
			if err != nil {
				return "", fmt.Errorf("stored override for %q is invalid (reset it): %w", section, err)
			}
			out, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				return "", fmt.Errorf("stored override for %q: %w", section, err)
			}
			return string(out), nil
		}
	}
	return defaultConfigSection(p, settings, section, xray)
}

// SetCoreConfigSection validates the JSON for a section, saves it into
// Settings.CoreOverrides, and returns the normalized section JSON.
// It does not restart anything: the frontend offers a Disconnect +
// Connect reload after a successful save.
func (a *App) SetCoreConfigSection(section, jsonText string) (string, error) {
	if !validCoreSection(section) {
		return "", fmt.Errorf("unknown section %q (want route|dns|inbound|experimental)", section)
	}
	v, err := validateCoreSectionJSON(section, jsonText)
	if err != nil {
		return "", err
	}
	// An empty section is "no override", not an override that deletes the
	// rendered block at connect (see mergeCoreOverrides). Clear the key and
	// hand back the default the editor shows anyway, so saving an emptied
	// box can never leave a section-deleter stored.
	if isEmptyOverride(v) {
		if err := a.ResetCoreConfigSection(section); err != nil {
			return "", err
		}
		return a.GetCoreConfigSection(section)
	}
	norm, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("normalize: %w", err)
	}
	if err := a.store.UpdateCoreOverrides(func(m map[string]json.RawMessage) bool {
		m[section] = norm
		return true
	}); err != nil {
		return "", err
	}
	return string(norm), nil
}

// ResetCoreConfigSection clears the per-section override so the
// manager renders the default again. Missing entries are a no-op.
func (a *App) ResetCoreConfigSection(section string) error {
	if !validCoreSection(section) {
		return fmt.Errorf("unknown section %q (want route|dns|inbound|experimental)", section)
	}
	return a.store.UpdateCoreOverrides(func(m map[string]json.RawMessage) bool {
		if _, ok := m[section]; !ok {
			return false
		}
		delete(m, section)
		return true
	})
}

// --- Advanced Mode Phase F: backup, restore, reset ---
//
// ExportAllData snapshots settings, profiles, subscriptions and
// CoreOverrides into one versioned JSON blob; ImportAllData validates
// a blob fully before replacing anything; ViewRawConfig renders the
// exact config the active core would receive; ResetToDefaults wipes
// back to DefaultSettings behind a confirm token.

// ExportAllData returns a single JSON blob with settings, profiles,
// subscriptions and every CoreOverrides section, for the user to save
// anywhere.
func (a *App) ExportAllData() (string, error) {
	s := a.store.GetSettings()
	blob := BackupBlob{
		Version:       backupVersion,
		ExportedAt:    time.Now().UTC().Format(time.RFC3339),
		Settings:      s,
		Profiles:      a.store.ListProfiles(),
		Subscriptions: s.Subscriptions,
		CoreOverrides: s.CoreOverrides,
	}
	data, err := json.MarshalIndent(blob, "", "  ")
	if err != nil {
		return "", fmt.Errorf("export: %w", err)
	}
	return string(data), nil
}

// backupFile is the validated shape of an import blob: every section
// stays raw until its own check passes, so a bad field aborts before
// the store is touched.
type backupFile struct {
	Version       int             `json:"version"`
	Settings      json.RawMessage `json:"settings"`
	Profiles      json.RawMessage `json:"profiles"`
	Subscriptions json.RawMessage `json:"subscriptions"`
	CoreOverrides json.RawMessage `json:"coreOverrides"`
}

// ImportAllData replaces settings, profiles, subscriptions and
// CoreOverrides with the given blob after validation. On any error
// nothing changes; each error names the bad field.
func (a *App) ImportAllData(blob string) error {
	var f backupFile
	if err := json.Unmarshal([]byte(blob), &f); err != nil {
		return fmt.Errorf("backup: invalid JSON: %w", err)
	}
	if f.Version != backupVersion {
		return fmt.Errorf("backup: bad \"version\" %d (want %d)", f.Version, backupVersion)
	}
	if len(f.Settings) == 0 {
		return fmt.Errorf("backup: missing \"settings\"")
	}
	var s Settings
	if err := json.Unmarshal(f.Settings, &s); err != nil {
		return fmt.Errorf("backup: bad \"settings\": %w", err)
	}
	if err := validateMixedPort(s.MixedPort); err != nil {
		return fmt.Errorf("backup: bad \"settings.mixedPort\": %w", err)
	}
	var profiles []Profile
	if len(f.Profiles) > 0 {
		if err := json.Unmarshal(f.Profiles, &profiles); err != nil {
			return fmt.Errorf("backup: bad \"profiles\": %w", err)
		}
	}
	for i := range profiles {
		p := &profiles[i]
		if p.ID == "" {
			id, err := newID()
			if err != nil {
				return fmt.Errorf("backup: bad \"profiles[%d]\": %w", i, err)
			}
			p.ID = id
		} else if !validProfileID(p.ID) {
			return fmt.Errorf("backup: bad \"profiles[%d].id\": not a safe identifier", i)
		}
		if strings.TrimSpace(p.Name) == "" {
			return fmt.Errorf("backup: bad \"profiles[%d].name\": empty", i)
		}
		if err := validateProfileForSave(*p); err != nil {
			return fmt.Errorf("backup: bad \"profiles[%d]\": %w", i, err)
		}
	}
	var subs []Subscription
	if len(f.Subscriptions) > 0 {
		if err := json.Unmarshal(f.Subscriptions, &subs); err != nil {
			return fmt.Errorf("backup: bad \"subscriptions\": %w", err)
		}
	}
	for i := range subs {
		if strings.TrimSpace(subs[i].URL) == "" {
			return fmt.Errorf("backup: bad \"subscriptions[%d].url\": empty", i)
		}
	}
	overrides := map[string]json.RawMessage{}
	if len(f.CoreOverrides) > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(f.CoreOverrides, &raw); err != nil {
			return fmt.Errorf("backup: bad \"coreOverrides\": %w", err)
		}
		for sec, val := range raw {
			if sec != rawOverrideKey && !validCoreSection(sec) {
				return fmt.Errorf("backup: bad \"coreOverrides[%s]\": unknown section", sec)
			}
			v, err := validateCoreSectionJSON(sec, string(val))
			if err != nil {
				return fmt.Errorf("backup: bad \"coreOverrides[%s]\": %w", sec, err)
			}
			norm, err := json.Marshal(v)
			if err != nil {
				return fmt.Errorf("backup: bad \"coreOverrides[%s]\": %w", sec, err)
			}
			overrides[sec] = norm
		}
	}
	// Top-level subscriptions are the source of truth.
	s.Subscriptions = subs
	s.CoreOverrides = overrides
	old := a.store.GetSettings()
	if err := a.store.restoreAll(s, profiles); err != nil {
		return err
	}
	a.singbox.setCorePath(s.CorePath)
	a.xray.setXrayPath(s.XrayPath)
	if s.GeoIPDBPath != old.GeoIPDBPath {
		a.geo.Configure(s.GeoIPDBPath)
	}
	return nil
}

// mihomoConfigEditorMessage explains why the Advanced config readers
// refuse a mihomo target: those editors slice sing-box/Xray sections out
// of a rendered document and store app-wide overrides the mihomo renderer
// never merges, so showing one would offer an edit that cannot take
// effect. The live document is still readable while connected.
const mihomoConfigEditorMessage = "The mihomo core renders its own Clash Meta document, so the section and raw config editors do not apply to it. Connect the profile and use Backup → View raw config to read what mihomo was given."

// renderActiveConfig renders the exact config JSON the given profile
// would receive on the next Connect, overrides merged in.
func renderActiveConfig(p *Profile, settings Settings) (string, error) {
	if p.Core.IsXray() || spoofTransportXray(p, settings) {
		addr := settings.XrayAPIAddress
		if addr == "" {
			addr = "127.0.0.1:10085"
		}
		return BuildXrayConfig(p, settings, addr)
	}
	if p.Core.IsMihomo() {
		return "", fmt.Errorf("%s", mihomoConfigEditorMessage)
	}
	return BuildSingBoxConfig(p, settings)
}

// PreviewProfileConfig renders a profile through the existing core
// builders using the currently selected Core Engine (or the explicit
// engine when supplied) without saving or connecting. It works for
// every native protocol, including mihomo (which the section editors
// refuse).
func (a *App) PreviewProfileConfig(p Profile, engine string) (string, error) {
	settings := a.store.GetSettings()
	if strings.TrimSpace(engine) != "" {
		normalized, err := normalizeCoreEngine(engine)
		if err != nil {
			return "", err
		}
		settings.CoreEngine = normalized
	}
	if p.Name == "" {
		p.Name = "preview"
	}
	if isWireGuardProfile(&p) {
		if err := validateWireGuardProfile(&p); err != nil {
			return "", err
		}
	}
	if err := validateProfileForSave(p); err != nil {
		return "", err
	}
	choice, err := resolveProfileCore(&p, settings)
	if err != nil {
		return "", err
	}
	target := choice.Profile
	switch choice.Profile.Core {
	case CoreXray:
		addr := settings.XrayAPIAddress
		if addr == "" {
			addr = "127.0.0.1:10085"
		}
		return BuildXrayConfig(&target, settings, addr)
	case CoreMihomo:
		return BuildMihomoConfig(&target, settings, 19090, "nekogo-preview")
	default:
		return BuildSingBoxConfig(&target, settings)
	}
}

// ViewRawConfig returns the exact config JSON the active core would
// receive on the next Connect, CoreOverrides merged in. It is empty
// (no error) when no profile is connected.
func (a *App) ViewRawConfig() (string, error) {
	_, id, running := a.cores.Status()
	if !running {
		return "", nil
	}
	p, ok := a.store.GetProfile(id)
	if !ok {
		return "", nil
	}
	core, _, _ := a.cores.Status()
	switch core {
	case CoreXray.String():
		p.Core = CoreXray
	case CoreMihomo.String():
		p.Core = CoreMihomo
	case CoreSingBox.String():
		p.Core = CoreSingBox
	}
	if p.Core.IsMihomo() {
		// The document the running child was actually given: mihomo's
		// controller port and secret are chosen per Start, so only the
		// manager can report them.
		if a.mihomoMgr == nil {
			return "", nil
		}
		return a.mihomoMgr.LiveConfig(), nil
	}
	return renderActiveConfig(&p, a.store.GetSettings())
}

// validateRawConfig runs the Phase G light schema over a full config
// object: the same per-section rules Phase E enforces (inbounds must
// be an array; route/routing/dns/experimental must be objects when
// present), core-agnostic so one blob works for either engine.
func validateRawConfig(v map[string]any) error {
	// Saving a raw override also wipes every section override, so an
	// empty document would cost the user their edits and leave a config
	// no engine can start.
	if len(v) == 0 {
		return fmt.Errorf("raw config must be a non-empty JSON object")
	}
	if inb, ok := v["inbounds"]; ok && inb != nil {
		if _, ok := inb.([]any); !ok {
			return fmt.Errorf("\"inbounds\" must be a JSON array")
		}
	}
	for _, k := range []string{"route", "routing", "dns", "experimental"} {
		if sec, ok := v[k]; ok && sec != nil {
			if _, ok := sec.(map[string]any); !ok {
				return fmt.Errorf("%q must be a JSON object", k)
			}
		}
	}
	return nil
}

// GetRawConfig returns the complete rendered config for the active
// profile, every Phase E override (and the raw override itself)
// already merged in, as pretty-printed JSON.
func (a *App) GetRawConfig() (string, error) {
	p, settings, err := a.resolveConfigTarget()
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", fmt.Errorf("no profiles: add a profile first")
	}
	raw, err := renderActiveConfig(p, settings)
	if err != nil {
		return "", err
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return "", fmt.Errorf("render: %w", err)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", fmt.Errorf("render: %w", err)
	}
	return string(out), nil
}

// SetRawConfig replaces the entire config JSON for the active
// profile: syntax plus the light schema are validated, the blob is
// stored as CoreOverrides["*"], and every Phase E section override
// is cleared first so the raw edit is authoritative. Returns the
// canonical pretty-printed form. An empty input clears the raw
// override (the Reset path — no extra bound method needed) and
// returns the re-rendered section-by-section default.
func (a *App) SetRawConfig(jsonText string) (string, error) {
	if strings.TrimSpace(jsonText) == "" {
		if err := a.store.UpdateCoreOverrides(func(m map[string]json.RawMessage) bool {
			if _, ok := m[rawOverrideKey]; !ok {
				return false
			}
			delete(m, rawOverrideKey)
			return true
		}); err != nil {
			return "", err
		}
		return a.GetRawConfig()
	}
	var full map[string]any
	if err := json.Unmarshal([]byte(jsonText), &full); err != nil {
		return "", fmt.Errorf("invalid JSON: %w", err)
	}
	if err := validateRawConfig(full); err != nil {
		return "", err
	}
	norm, err := json.Marshal(full)
	if err != nil {
		return "", fmt.Errorf("normalize: %w", err)
	}
	if err := a.store.UpdateCoreOverrides(func(m map[string]json.RawMessage) bool {
		m[rawOverrideKey] = norm
		for _, sec := range coreConfigSections {
			delete(m, sec)
		}
		return true
	}); err != nil {
		return "", err
	}
	pretty, err := json.MarshalIndent(full, "", "  ")
	if err != nil {
		return "", fmt.Errorf("normalize: %w", err)
	}
	return string(pretty), nil
}

// ReloadCoreNow stops the active core if running, then reconnects the
// active profile. Used after Phase E/Phase G saves. Test hook:
// coreStarter (normally nil) replaces the real Start like Connect.
func (a *App) ReloadCoreNow() error {
	_, id, running := a.cores.Status()
	if running {
		if err := a.cores.Stop(); err != nil {
			return fmt.Errorf("stop: %w", err)
		}
	}
	if id == "" {
		id = a.store.GetSettings().ActiveProfileID
	}
	if id == "" {
		return fmt.Errorf("no active profile to reload")
	}
	p, ok := a.store.GetProfile(id)
	if !ok {
		return fmt.Errorf("active profile %q not found", id)
	}
	start := a.coreStarter
	if start == nil {
		start = func(p *Profile, s Settings) error { return a.cores.Start(p, s) }
	}
	if err := start(&p, a.store.GetSettings()); err != nil {
		// Same contract as Connect: the Stop above closed the listener and
		// reports no EngineExit, so a failed restart must not leave the OS
		// proxy pointing at a port nothing listens on.
		if _, _, running := a.cores.Status(); !running {
			a.revertSystemProxyOnExit("failed reload")
		}
		return fmt.Errorf("start: %w", err)
	}
	a.refreshTray()
	return nil
}

// resetAllToken is the literal confirm token ResetToDefaults requires.
const resetAllToken = "RESET-ALL"

// ResetToDefaults clears settings, profiles, subscriptions and
// CoreOverrides back to DefaultSettings. Anything but the literal
// "RESET-ALL" token is refused so a stray call cannot wipe data.
func (a *App) ResetToDefaults(confirm string) error {
	if confirm != resetAllToken {
		return fmt.Errorf("refusing reset without the %q confirm token", resetAllToken)
	}
	if err := a.store.restoreAll(DefaultSettings(), nil); err != nil {
		return err
	}
	a.singbox.setCorePath("")
	a.xray.setXrayPath("")
	a.geo.Configure("")
	return nil
}
