// Backend bridge. In production (Wails3 webview) calls go to the bound Go
// service via the generated bindings in ../../bindings (wails3 generate
// bindings -ts, using @wailsio/runtime $Call.ByID).
// During `vite dev` (plain browser, no Wails runtime) the probe in init()
// fails and the stores fall back to mock data.
import * as App from '../bindings/nekogo/app.js'
import { ref } from 'vue'
import type { AetherIdentityImportResult, AetherKeyInfo, AetherKeysSettings, AetherKeysStatus, AetherScanHistoryEntry, AetherScanResult, AetherScanStatus, AetherSNIHealth, ChainExitMap, CloudflareApplyRequest, CloudflareScanRequest, CloudflareScanResult, CloudflareScanStatus, ConfigRepairReport, ConnectionList, ConnectTrace, ConnStatus, CountryRefreshResult, DiagnosticsExport, GeoIPStatus, HelperAuditEntry, IPTestResult, KillSwitchStatus, KillSwitchTestResult, LastNetworkResults, LinkImportResult, LogEntry, MemoryStats, PrivilegeStatus, Profile, ProfileValidation, Settings, SNIAutoScanHistoryEntry, SNIPairResult, SNIScanStatus, SNIConfig, SpoofPreviewResult, SpoofStats, SpoofStatus, SpeedTestResult, Stats, Subscription, TestResult, TorBridgeRefreshResult, UpdatableComponent, URLTestResult } from './types'
import { defaultSettings } from './types'

let useBackend = false
let probed = false

/** Reactive mirror of backend availability (BUG-017): `available()` is a
 *  plain closure templates cannot watch, so views bind to this ref for
 *  offline-disabled states instead. Set once by init(). */
export const backendAvailable = ref(false)

/** What the UI shows until the backend reports its version — and in
 *  `vite dev`, where there is no backend to ask. Deliberately not a release
 *  number: the right-panel card and the About tab both render this, and the
 *  previous literal "1.0.0" claimed a version the running build never had. */
export const versionPending = 'dev'

function withTimeout<T>(p: Promise<T>, ms: number): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const t = window.setTimeout(() => reject(new Error('backend probe timeout')), ms)
    Promise.resolve(p).then(
      (v) => {
        window.clearTimeout(t)
        resolve(v)
      },
      (e) => {
        window.clearTimeout(t)
        reject(e)
      },
    )
  })
}

const emptyStats: Stats = { uplink: 0, downlink: 0, running: false, core: '' }

export const backend = {
  available: () => backendAvailable.value,

  /** Probe the Wails runtime once. Must run before any store loads. */
  async init(): Promise<boolean> {
    if (probed) return useBackend
    probed = true
    try {
      await withTimeout(App.AppVersion(), 2000)
      useBackend = true
    } catch {
      useBackend = false
    }
    backendAvailable.value = useBackend
    return useBackend
  },

  listProfiles: () => Promise.resolve(App.ListProfiles()) as Promise<Profile[]>,
  saveProfile: (p: Profile) =>
    Promise.resolve(
      App.SaveProfile(p as unknown as Parameters<typeof App.SaveProfile>[0]),
    ) as Promise<Profile>,
  deleteProfile: (id: string) => Promise.resolve(App.DeleteProfile(id)),
  renameProxyGroup: (oldName: string, newName: string) => Promise.resolve(App.RenameProxyGroup(oldName, newName)),
  removeProxyGroup: (name: string) => Promise.resolve(App.RemoveProxyGroup(name)),
  // BUG-013: fall back to defaults when the binding ever resolves
  // null/undefined, so the shell never deref-crashes on startup.
  getSettings: async (): Promise<Settings> =>
    // Generated bindings type Go string fields as plain string; the UI
    // narrows a few of them (e.g. sniAutoScanStrategy) to literal unions.
    ((await App.GetSettings()) ?? { ...defaultSettings }) as Settings,
  saveSettings: (s: Settings) =>
    Promise.resolve(App.SaveSettings(s as unknown as Parameters<typeof App.SaveSettings>[0])),
  connect: (id: string) => Promise.resolve(App.Connect(id)),
  disconnect: () => Promise.resolve(App.Disconnect()),
  // Stop-then-start in one backend call, so the Reconnect mode the
  // backend reads can decide what happens to the exit chain in between —
  // a client-side disconnect would already have reaped it.
  reconnect: (id: string) => Promise.resolve(App.Reconnect(id)),
  aetherScan: async (p: Profile): Promise<AetherScanResult> => {
    const r = await App.AetherScan(p as unknown as Parameters<typeof App.AetherScan>[0])
    if (!r) throw new Error('scan returned no endpoint')
    return r as unknown as AetherScanResult
  },
  aetherScanCancel: () => Promise.resolve(App.AetherScanCancel()),
  aetherScanEndpoints: async (count = 1, timeoutMs = 0): Promise<AetherScanResult[]> =>
    (await App.AetherScanEndpoints(count, timeoutMs)) ?? [],
  aetherScanProfileEndpoints: async (
    p: Profile,
    count = 1,
    timeoutMs = 0,
  ): Promise<AetherScanResult[]> =>
    (await App.AetherScanProfileEndpoints(
      p as unknown as Parameters<typeof App.AetherScanProfileEndpoints>[0],
      count,
      timeoutMs,
    )) ?? [],
  aetherScanStatus: async (): Promise<AetherScanStatus> =>
    (await App.AetherScanStatus()) ?? { running: false, done: 0, total: 0 },
  aetherCancelScan: () => Promise.resolve(App.AetherCancelScan()),
  aetherListScanResults: async (): Promise<AetherScanResult[]> =>
    (await App.AetherListScanResults()) ?? [],
  aetherClearScanResults: () => Promise.resolve(App.AetherClearScanResults()),
  aetherSaveScanResultAsConfig: async (index: number, name = ''): Promise<Profile> =>
    (await App.AetherSaveScanResultAsConfig(index, name)) as unknown as Profile,
  aetherScanLogs: async (sinceID = 0): Promise<LogEntry[]> =>
    (await App.AetherScanLogs(sinceID)) ?? [],
  /** The engine line these settings render, for the Aether command box. */
  aetherCommandPreview: async (p: Profile): Promise<string> =>
    (await App.AetherCommandPreview(p as unknown as Parameters<typeof App.AetherCommandPreview>[0])) ?? '',
  /** WARP keys: the identities held, the live renewal, and the run that
   *  registers new ones. RenewKeys blocks until the keys are in place. */
  aetherKeysList: async (): Promise<AetherKeyInfo[]> => (await App.AetherKeysList()) ?? [],
  aetherKeysProgress: async (): Promise<AetherKeysStatus> =>
    (await App.AetherKeysProgress()) ?? { running: false },
  aetherKeysPreview: async (s: AetherKeysSettings): Promise<string> =>
    (await App.AetherKeysPreview(s as unknown as Parameters<typeof App.AetherKeysPreview>[0])) ?? '',
  saveAetherKeysSettings: (s: AetherKeysSettings) =>
    Promise.resolve(
      App.SaveAetherKeysSettings(s as unknown as Parameters<typeof App.SaveAetherKeysSettings>[0]),
    ),
  aetherCancelKeys: () => Promise.resolve(App.AetherCancelKeys()),
  aetherRenewKeys: async (s: AetherKeysSettings): Promise<AetherKeyInfo[]> =>
    (await App.AetherRenewKeys(s as unknown as Parameters<typeof App.AetherRenewKeys>[0])) ?? [],
  /** Feature 14: probe every name in the MASQUE SNI list. */
  aetherMasqueSNIHealth: async (value: string): Promise<AetherSNIHealth[]> =>
    (await App.AetherMasqueSNIHealth(value)) ?? [],
  /** Feature 15: ranked results (stored order untouched) and run history. */
  aetherRankedScanResults: async (): Promise<AetherScanResult[]> =>
    (await App.AetherRankedScanResults()) ?? [],
  aetherScanHistory: async (): Promise<AetherScanHistoryEntry[]> =>
    (await App.AetherScanHistory()) ?? [],
  /** Feature 16: per-leg exit map of the live chain. */
  chainExitMap: async (attempts = 3): Promise<ChainExitMap> =>
    (await App.ChainExitMap(attempts)) ?? { running: false, legs: [], checkedAt: '' },
  /** Feature 17: passphrase-encrypted WARP/Aether identity package. */
  aetherExportIdentity: async (passphrase: string): Promise<string> =>
    (await App.AetherExportIdentity(passphrase)) ?? '',
  /** Native Save dialog for the encrypted identity package; '' on cancel. */
  saveAetherIdentity: (passphrase: string, suggestedName: string): Promise<string> =>
    Promise.resolve(App.SaveAetherIdentityAs(passphrase, suggestedName)),
  aetherImportIdentity: async (dataBase64: string, passphrase: string): Promise<AetherIdentityImportResult> =>
    (await App.AetherImportIdentity(dataBase64, passphrase)) as unknown as AetherIdentityImportResult,
  /** Feature 19: Tor bridge list refresh with TTL cache. */
  torBridgeStatus: async (): Promise<TorBridgeRefreshResult> =>
    (await App.TorBridgeStatus()) ?? { fromCache: false, ageSeconds: 0, ttlSeconds: 0, lines: [], obfs4: 0, snowflake: 0 },
  torBridgeRefresh: async (force = false): Promise<TorBridgeRefreshResult> =>
    (await App.TorBridgeRefresh(force)) as unknown as TorBridgeRefreshResult,
  applyTorBridges: (lines: string[]) => Promise.resolve(App.ApplyTorBridges(lines)),
  status: async (): Promise<ConnStatus> => {
    const m = await App.Status()
    return {
      core: String(m?.['core'] ?? 'sing-box'),
      profileId: String(m?.['profileId'] ?? ''),
      running: Boolean(m?.['running']),
      connectBusy: Boolean(m?.['connectBusy']),
      lastError: String(m?.['lastError'] ?? ''),
      connectedAt: Number(m?.['connectedAt'] ?? 0),
      torBootPct: Number(m?.['torBootPct'] ?? 0),
      torBootBudgetSec: Number(m?.['torBootBudgetSec'] ?? 0),
    }
  },
  getStats: async (): Promise<Stats> => {
    const s = await App.GetStats()
    if (!s) return { ...emptyStats }
    return {
      uplink: s.uplink ?? 0,
      downlink: s.downlink ?? 0,
      uplinkByTag: s.uplinkByTag as Record<string, number> | undefined,
      downlinkByTag: s.downlinkByTag as Record<string, number> | undefined,
      running: s.running ?? false,
      core: s.core ?? '',
      apiDown: (s as { apiDown?: boolean }).apiDown ?? false,
    }
  },
  lastError: () => Promise.resolve(App.LastError()),
  // BUG-014: the plain listConnections wrapper projected only
  // connections, silently dropping the Truncated flag (capped at 500)
  // — deleted. All callers use listConnectionsFull, which preserves it.
  listConnectionsFull: () =>
    Promise.resolve(App.ListConnections()) as Promise<ConnectionList>,
  testProfile: async (id: string, timeoutMs: number): Promise<TestResult> => {
    const r = await App.TestProfile(id, timeoutMs)
    if (!r) return { outboundTag: '', latencyMs: -1, error: 'no result' }
    return { outboundTag: r.outboundTag ?? '', latencyMs: r.latencyMs ?? -1, error: r.error }
  },
  recentLogs: (n = 300) => Promise.resolve(App.RecentLogs(n)) as Promise<LogEntry[]>,
  appVersion: () => Promise.resolve(App.AppVersion()),
  openURL: (raw: string) => Promise.resolve(App.OpenURL(raw)),
  coreVersion: () => Promise.resolve(App.CoreVersion()),
  upstreamSingBoxVersion: () => Promise.resolve(App.UpstreamSingBoxVersion()),
  xrayVersion: () => Promise.resolve(App.XrayVersion()),
  mihomoVersion: () => Promise.resolve(App.MihomoVersion()),
  /** aether.exe is the engine that carries Tor (arti is linked into it)
   *  and Psiphon, so this is the "is Tor installed, and which one" query. */
  aetherVersion: () => Promise.resolve(App.AetherVersion()),
  runtimeInfo: () => Promise.resolve(App.RuntimeInfo()) as Promise<Record<string, string>>,
  openConfigFolder: () => Promise.resolve(App.OpenConfigFolder()),
  /** About -> Diagnostics: write a redacted support bundle and reveal it. */
  exportDiagnostics: async (): Promise<DiagnosticsExport> =>
    (await App.ExportDiagnostics()) as unknown as DiagnosticsExport,
  revealPath: (path: string) => Promise.resolve(App.RevealPath(path)),
  /** Advanced Settings: dedupe profiles, prune state, drop dangling refs. */
  repairConfig: async (): Promise<ConfigRepairReport> =>
    (await App.RepairConfig()) as unknown as ConfigRepairReport,
  detectCountry: async (id: string): Promise<Profile> => {
    const r = await App.DetectCountry(id)
    if (!r) throw new Error('empty country result')
    return r as unknown as Profile
  },
  refreshAllCountries: () =>
    Promise.resolve(App.RefreshAllCountries()) as Promise<CountryRefreshResult>,
  refreshCountriesProgress: () =>
    Promise.resolve(App.RefreshCountriesProgress()) as Promise<{ done: number; total: number; running: boolean }>,
  cancelRefreshCountries: () =>
    Promise.resolve(App.CancelRefreshCountries()),
  clearCountries: () => Promise.resolve(App.ClearCountries()),
  geoIPStatus: async (): Promise<GeoIPStatus> =>
    (await App.GeoIPStatus()) ?? { available: false, path: '', error: 'empty result' },
  /** DEBUG-ONLY: runs the window-close decision branch, returns hide|quit. */
  debugWindowClose: () => Promise.resolve(App.DebugWindowClose()),
  setCloseToTray: (enabled: boolean) =>
    Promise.resolve(App.SetCloseToTray(enabled)),
  getAutoRun: () =>
    Promise.resolve(App.GetAutoRun()),
  setStartOnBoot: (enabled: boolean) =>
    Promise.resolve(App.SetStartOnBoot(enabled)),
  listUpdatables: () =>
    Promise.resolve(App.ListUpdatables()) as Promise<UpdatableComponent[]>,
  /** Rows from stored state only: no engine probe, no network. */
  listUpdatablesCached: () =>
    Promise.resolve(App.ListUpdatablesCached()) as Promise<UpdatableComponent[]>,
  checkUpdates: (ids: string[]) =>
    Promise.resolve(App.CheckUpdates(ids)) as Promise<UpdatableComponent[]>,
  setUpdatableEnabled: (id: string, enabled: boolean) =>
    Promise.resolve(App.SetUpdatableEnabled(id, enabled)),
  updaterProxyEnabled: () => Promise.resolve(App.UpdaterProxyEnabled()),
  setUpdaterProxyEnabled: (enabled: boolean) => Promise.resolve(App.SetUpdaterProxyEnabled(enabled)),
  cancelUpdate: (id: string) => Promise.resolve(App.CancelUpdate(id)),
  updateComponent: async (id: string): Promise<UpdatableComponent> =>
    (await App.UpdateComponent(id)) ?? { id, name: id, current: '', latest: '', updateAvail: false, checkEnabled: true, lastError: 'empty result' },
  /** Preflight findings a Save/Connect would hit, computed without
   *  persisting or opening a listener. */
  validateProfile: async (p: Profile): Promise<ProfileValidation> =>
    (await App.ValidateProfile(
      p as unknown as Parameters<typeof App.ValidateProfile>[0],
    )) ?? { ok: true, issues: [] },
  previewLinks: async (text: string): Promise<LinkImportResult> => {
    const r = await App.PreviewLinks(text)
    if (!r) return { profiles: [], invalid: 0, issues: [] }
    return {
      profiles: (r.profiles ?? []) as unknown as Profile[],
      invalid: r.invalid ?? 0,
      issues: (r.issues ?? []) as LinkImportResult['issues'],
    }
  },
  importLinks: async (text: string): Promise<LinkImportResult> => {
    const r = await App.ImportLinks(text)
    if (!r) return { profiles: [], invalid: 0, issues: [] }
    return {
      profiles: (r.profiles ?? []) as unknown as Profile[],
      invalid: r.invalid ?? 0,
      issues: (r.issues ?? []) as LinkImportResult['issues'],
    }
  },
  /** Same as importLinks, with a display name for the subscription feed. */
  importLinksNamed: async (text: string, name: string): Promise<LinkImportResult> => {
    const r = await App.ImportLinksNamed(text, name)
    if (!r) return { profiles: [], invalid: 0, issues: [] }
    return {
      profiles: (r.profiles ?? []) as unknown as Profile[],
      invalid: r.invalid ?? 0,
      issues: (r.issues ?? []) as LinkImportResult['issues'],
    }
  },
  updateSubscriptions: async (): Promise<LinkImportResult> => {
    const r = await App.UpdateSubscriptions()
    if (!r) return { profiles: [], invalid: 0, issues: [] }
    return {
      profiles: (r.profiles ?? []) as unknown as Profile[],
      invalid: r.invalid ?? 0,
      issues: (r.issues ?? []) as LinkImportResult['issues'],
    }
  },
  listSubscriptions: async (): Promise<Subscription[]> =>
    (await App.ListSubscriptions()) ?? [],
  /** Removes a feed record; with alsoProfiles its imported profiles go
   *  too. Returns the number of deleted profiles. */
  deleteSubscription: async (url: string, alsoProfiles: boolean): Promise<number> =>
    (await App.DeleteSubscription(url, alsoProfiles)) ?? 0,
  setSubscriptionEnabled: (url: string, enabled: boolean): Promise<void> =>
    Promise.resolve(App.SetSubscriptionEnabled(url, enabled)),
  editSubscription: async (oldUrl: string, newUrl: string, name: string): Promise<LinkImportResult> => {
    const r = await App.EditSubscription(oldUrl, newUrl, name)
    if (!r) return { profiles: [], invalid: 0 }
    return { profiles: (r.profiles ?? []) as unknown as Profile[], invalid: r.invalid ?? 0 }
  },
  buildShareLink: (id: string) =>
    Promise.resolve(App.BuildShareLink(id)),
  // Advanced Mode Phase C: core network tools (Console -> Network).
  // BUG-016: every pointer-returning binding can resolve null — guard
  // like the testProfile/previewLinks siblings instead of casting blind.
  startIPTest: async (): Promise<IPTestResult> =>
    (await App.StartIPTest()) ?? { error: 'empty result' },
  startSpeedTest: async (): Promise<SpeedTestResult> =>
    (await App.StartSpeedTest()) ?? { error: 'empty result' },
  startURLTest: async (url: string, timeoutMs: number): Promise<URLTestResult> =>
    (await App.StartURLTest(url, timeoutMs)) ?? { url, latencyMs: -1, ok: false, error: 'empty result' },
  stopTest: () => Promise.resolve(App.StopTest()),
  lastNetworkResults: async (): Promise<LastNetworkResults> => {
    // HOTFIX: the Go side returns an empty struct when idle, but a null
    // can still arrive (rejected-then-caught shapes, older bindings).
    // BUG-015: normalize to { speedRunning: false } — speedRunning is a
    // required boolean in the contract, and {} leaves it undefined.
    const r = await App.LastNetworkResults()
    return ({ speedRunning: false, ...((r ?? {}) as unknown as Record<string, unknown>) } as unknown) as LastNetworkResults
  },
  // Advanced Mode Phase E: core config section editors
  // (Settings -> Advanced). Get returns pretty section JSON
  // (override or manager default); Set validates, stores and
  // returns the normalized JSON; Reset drops the override.
  getCoreConfigSection: (section: string) =>
    Promise.resolve(App.GetCoreConfigSection(section)),
  setCoreConfigSection: (section: string, jsonText: string) =>
    Promise.resolve(App.SetCoreConfigSection(section, jsonText)),
  resetCoreConfigSection: (section: string) =>
    Promise.resolve(App.ResetCoreConfigSection(section)),
  // Advanced Mode Phase G: raw config editor
  // (Settings -> Advanced -> Raw Config).
  getRawConfig: () => Promise.resolve(App.GetRawConfig()),
  setRawConfig: (jsonText: string) => Promise.resolve(App.SetRawConfig(jsonText)),
  reloadCoreNow: () => Promise.resolve(App.ReloadCoreNow()),
  // Advanced Mode Phase F: backup, restore, reset
  // (Settings -> Advanced -> Backup).
  exportAllData: () => Promise.resolve(App.ExportAllData()),
  /** Native Save dialog for the full backup; returns '' on cancel. */
  saveAllData: (suggestedName: string): Promise<string> =>
    Promise.resolve(App.SaveAllDataAs(suggestedName)),
  /** Native Save dialog for a text export (e.g. selected profiles). */
  saveTextFile: (suggestedName: string, content: string): Promise<string> =>
    Promise.resolve(App.SaveTextFile(suggestedName, content)),
  importAllData: (blob: string) => Promise.resolve(App.ImportAllData(blob)),
  viewRawConfig: () => Promise.resolve(App.ViewRawConfig()),
  resetToDefaults: (confirm: string) => Promise.resolve(App.ResetToDefaults(confirm)),
  relaunchAsAdminOnly: () =>
    Promise.resolve(App.RelaunchAsAdminOnly()),
  relaunchAsAdmin: () =>
    Promise.resolve(App.RelaunchAsAdmin()),
  // Advanced Mode Phase D: system tools (Console -> System).
  isPrivileged: () => Promise.resolve(App.IsPrivileged()),
  enableSystemProxyGUI: () =>
    Promise.resolve(App.EnableSystemProxyGUI()),
  disableSystemProxyGUI: () =>
    Promise.resolve(App.DisableSystemProxyGUI()),
  getSystemProxyState: () =>
    Promise.resolve(App.GetSystemProxyState()),
  setSystemDNS: (clear: boolean) =>
    Promise.resolve(App.SetSystemDNS(clear)),
  isSupported: (kind: string) =>
    Promise.resolve(App.IsSupported(kind)),
  // Shared Cloudflare TLS scanner (Settings -> Tools and endpoint pickers).
  scanCloudflare: async (req: CloudflareScanRequest): Promise<CloudflareScanResult[]> =>
    (await App.ScanCloudflare(req as unknown as Parameters<typeof App.ScanCloudflare>[0])) ?? [],
  cloudflareScanStatus: async (): Promise<CloudflareScanStatus> =>
    (await App.CloudflareScanStatus()) ?? { running: false, done: 0, total: 0, succeeded: 0, failed: 0 },
  cancelCloudflareScan: () => Promise.resolve(App.CancelCloudflareScan()),
  getCloudflareScanResults: async (): Promise<CloudflareScanResult[]> =>
    (await App.GetCloudflareScanResults()) ?? [],
  clearCloudflareScanResults: () => Promise.resolve(App.ClearCloudflareScanResults()),
  cloudflareScanExportJSON: (results: CloudflareScanResult[]): Promise<string> =>
    Promise.resolve(App.CloudflareScanExportJSON(results as unknown as Parameters<typeof App.CloudflareScanExportJSON>[0])),
  cloudflareScanExportIPPort: (results: CloudflareScanResult[]): Promise<string> =>
    Promise.resolve(App.CloudflareScanExportIPPort(results as unknown as Parameters<typeof App.CloudflareScanExportIPPort>[0])),
  applyCloudflareScanResult: async (req: CloudflareApplyRequest): Promise<Settings> =>
    (await App.ApplyCloudflareScanResult(req as unknown as Parameters<typeof App.ApplyCloudflareScanResult>[0])) as unknown as Settings,
  previewProfileConfig: (p: Profile, engine: string): Promise<string> =>
    Promise.resolve(App.PreviewProfileConfig(p as unknown as Parameters<typeof App.PreviewProfileConfig>[0], engine)),
  cacheHTTP: (url: string) => Promise.resolve(App.CacheHTTP(url)),
  // SNI Spoofing tab (sni-spoof.exe engine, CoreSpoof).
  spoofGetStatus: async (): Promise<SpoofStatus> =>
    (await App.SpoofGetStatus()) ?? { running: false, listenPort: 0, startedAt: '', uptime: 0, lastError: '' },
  spoofGetStats: async (): Promise<SpoofStats | null> =>
    (await App.SpoofGetStats()) as unknown as SpoofStats | null,
  spoofClearStats: async (): Promise<SpoofStats | null> =>
    (await App.SpoofClearStats()) as unknown as SpoofStats | null,
  spoofGetConfig: async (): Promise<SNIConfig> =>
    (await App.SpoofGetConfig()) ?? {},
  spoofSetConfig: (cfg: SNIConfig) =>
    Promise.resolve(App.SpoofSetConfig(cfg as unknown as Parameters<typeof App.SpoofSetConfig>[0])),
  spoofStart: (profileId: string) =>
    Promise.resolve(App.SpoofStart(profileId)),
  spoofUseProfile: async (profileId: string): Promise<Profile> => {
    const p = await App.SpoofUseProfile(profileId)
    if (!p) throw new Error('empty profile result')
    return p as unknown as Profile
  },
  generateSpoofProfile: async (sourceId: string, name: string): Promise<Profile> => {
    const p = await App.GenerateSpoofProfile(sourceId, name)
    if (!p) throw new Error('empty profile result')
    return p as unknown as Profile
  },
  spoofPreview: async (profileId: string): Promise<SpoofPreviewResult> =>
    (await App.SpoofPreview(profileId)) as unknown as SpoofPreviewResult,
  spoofStop: () => Promise.resolve(App.SpoofStop()),
  spoofGetLogs: async (sinceID = 0): Promise<LogEntry[]> =>
    (await App.SpoofGetLogs(sinceID)) ?? [],
  scanSNIPairs: async (ips: string[], snis: string[]): Promise<SNIPairResult[]> =>
    (await App.ScanSNIPairs(ips, snis)) ?? [],
  scanSNIStatus: async (): Promise<SNIScanStatus> =>
    (await App.ScanSNIStatus()) ?? { running: false, done: 0, total: 0 },
  cancelSNIScan: () => Promise.resolve(App.CancelSNIScan()),
  sniAutoScanHistory: async (): Promise<SNIAutoScanHistoryEntry[]> =>
    (await App.SNIAutoScanHistory()) ?? [],
  pingUseSpoofIP: (ip: string): Promise<SNIPairResult> =>
    Promise.resolve(App.SpoofPingAndUseIP(ip) as unknown as SNIPairResult),
  pingUseSpoofSNI: (host: string): Promise<SNIPairResult> =>
    Promise.resolve(App.SpoofPingAndUseSNI(host) as unknown as SNIPairResult),
  resetSNIDefaults: () => Promise.resolve(App.ResetSNIDefaults()),
  /** Feature 43: fail-closed kill switch + test button. */
  killSwitchStatus: async (): Promise<KillSwitchStatus> =>
    (await App.KillSwitchStatus()) as unknown as KillSwitchStatus,
  setKillSwitch: async (enabled: boolean): Promise<KillSwitchStatus> =>
    (await App.SetKillSwitch(enabled)) as unknown as KillSwitchStatus,
  killSwitchSelfTest: async (): Promise<KillSwitchTestResult> =>
    (await App.KillSwitchSelfTest()) as unknown as KillSwitchTestResult,
  /** Feature 44: elevated helper split + audit trail. */
  privilegeStatus: async (): Promise<PrivilegeStatus> =>
    (await App.PrivilegeStatus()) as unknown as PrivilegeStatus,
  ensureElevatedHelper: async (): Promise<PrivilegeStatus> =>
    (await App.EnsureElevatedHelper()) as unknown as PrivilegeStatus,
  helperAudit: async (): Promise<HelperAuditEntry[]> =>
    (await App.HelperAudit()) ?? [],
  /** Feature 46: memory/working-set stats and manual trim. */
  memoryStats: async (): Promise<MemoryStats> =>
    (await App.MemoryStats()) as unknown as MemoryStats,
  trimMemoryNow: async (): Promise<MemoryStats> =>
    (await App.TrimMemoryNow()) as unknown as MemoryStats,
  /** Feature 48: staged connect timings. */
  connectStages: async (): Promise<ConnectTrace | null> =>
    ((await App.ConnectStages()) ?? null) as unknown as ConnectTrace | null,
}
