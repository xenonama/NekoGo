# Changelog

All notable NekoGo changes are recorded here. The release workflow reads the
section whose heading matches the version in `VERSION`, so a release needs a
matching entry before its tag is pushed. Entries are grouped by release, newest
first.

## [Unreleased]

## [1.0.0-beta.18] - 2026-12-28

### Security

- **Credential exposure notice.** README, README_FA and the new SECURITY.md
  warn that commits `212aa6bc` and `4dbecb4b` contain
  `sni spoofing/spoof_config.txt` (about 6,600 subscription links with live
  credentials) in the public history, and give rotation guidance. The file
  stays untracked and excluded from exports.

### Added

- **Linux x86_64 release.** The release workflow now compiles and packages a
  portable Linux build (`NekoGo-Linux-v<version>-amd64.tar.gz`) on Ubuntu
  GitHub Actions alongside the Windows artifacts. The archive ships the
  Wails3/GTK3 GUI, `nekogo_core`, patched Xray (`patterniha/Xray-core`),
  official sing-box, mihomo and Aether with its `pt/` transports, plus
  upstream licenses and attribution. Linux configuration lives in
  `~/.config/nekogo`, and engines resolve as extensionless binaries from
  `bin/`.
- **PattN `dialMode` / Decoy222 support.** Profiles, links and the profile
  form carry the Xray `streamSettings.sockopt.dialMode` option (`oob`/`ttl`
  and Decoy222) from PattN by Patterniha (patterniha/PattN), rendered verbatim
  by NekoGo's Xray builder (including WireGuard outbounds) and validated
  against patterniha/Xray-core's grammar before save. Profiles with a
  `dialMode` run on Xray regardless of the global engine picker, the option
  round-trips through vless/trojan/vmess/WireGuard/aether share links, and
  the Xray updater/build now fetch patterniha/Xray-core (branch `decoy222`).
  Decoy222 works on Windows 10 as well as Windows 11: patterniha/Xray-core
  uses WinDivert when elevated and its TransmitFile path when not elevated.
  NekoGo Core has no Decoy222 implementation yet, so these profiles stay on
  Xray until that support is added.

### Changed

- **Linux builds and updates are platform-aware.** Linux resolves extensionless
  engine binaries from `bin/`, reports a clear Windows-only error for SNI
  spoofing instead of looking for WinDivert, and automatic/self updates explain
  that Linux builds are updated manually from the release archive. The Linux
  `nekogo_core` build omits `with_naive_outbound` (Naive outbound).
- **Linux limitations documented in the package.** TUN helper/admin elevation,
  system proxy, autostart, Windows Firewall kill switch, DPAPI credential
  encryption, the named-pipe control server/`nekogo-cli`, WinDivert SNI
  spoofing and the Windows update helper/manifest flow are unavailable on
  Linux. The GUI requires the GTK3 and WebKitGTK 4.1 runtime libraries.

### Fixed

- **Live traffic updates smoothly.** The SNI spoofing engine now emits its
  `[STATS]` snapshot every 200 ms instead of every 5 s, and the GUI samples
  cumulative counters at 4 Hz into a shared 240-point (60-second) series with
  time-based easing for the traffic chart and sparkline. This removes the
  choppy live-traffic jumps on SNI-spoof connections and keeps the Home card,
  traffic stats and traffic chart in sync. The B/s text readouts on the Home
  card and Console traffic stats refresh once per second from that same series
  so the numbers stay readable instead of flickering every sample.
- **TUN Reconnect keeps the internet up.** Reconnecting or disconnecting in
  TUN mode now waits for the core's full Box.Close (Wintun adapter removal and
  route cleanup) over the Stop RPC and for the old core process to exit before
  the next core starts; the GUI unload timeout is 25 s and only terminates the
  core after unload returns, and the core's Stop RPC, SIGTERM/waitpid shutdown
  and start-cleanup paths all wait for complete close. The vendored sing-tun
  fork flushes stale routes on Windows TUN Start/Close, replaces colliding
  routes and cleans partial route tables on failure, so a leftover `nekogo_tun`
  adapter or route table from an interrupted teardown can no longer blackhole
  traffic. The aether early-return teardown also clears the TUN stats session.
- **SNI spoofing generator converts decoy configs cleanly.** Promo `#...`
  suffixes left in ws/xhttp paths by decoy feeds corrupted the request target
  of generated SNI-spoofing profiles; the generator, save path and transport
  builders now cut the promo fragment while keeping real pre-`#` query
  parameters, and converted profiles drop Xray-only stream shaping
  (`dialMode`, finalmask, TLS fragment) so the spoof engine gets an intact
  ClientHello. Link import now splits the name at the last `#` and keeps
  query parameters after stray `#` characters, and Xray outbounds render the
  flat `settings` shape required by Xray 26.12+.
- **Decoy222 and IPv6 oob configs import and refresh on Xray.** Links carrying
  `dialMode` now resolve and store as Xray profiles instead of the sing-box
  default, and the Xray finalmask loader accepts the fork's full TCP mask list
  including the `merge` pass used by IPv6 oob configs. Subscription refresh
  fills missing `dialMode`, finalmask and fragment fields on existing profiles
  in place (preserving id, name, group and source) rather than skipping them
  or adding duplicates, and config load corrects the stored core for profiles
  that already carry those Xray-only stream-shaping fields. Stale
  `Decoy222`/`IPv6 oob` rows left on sing-box without shaping by older builds
  are also moved to Xray on load with the matching PattN preset
  (`Decoy222.auto.chatgpt.com` / `oob.0,0`), while converted SNI-spoofing
  profiles stay on the spoof core.
- **Aether connects without an administrator relaunch.** When an earlier
  elevated run left Administrators-owned identity files that best-effort ACL
  repair cannot change, startup and connect move the identity folder to a
  sibling `.locked-*` backup, keep the locked files untouched there, restore
  every accessible entry to a fresh writable folder, and let Aether provision
  accessible identities. The backup path and locked names are logged.
- **Tor bootstrap is visible while connecting.** `Status()` now reports the
  live Tor bootstrap percentage and that run's readiness budget for standalone
  `tor.exe` (`Bootstrapped N%`) and Aether's arti client (display-only
  `tor reaching the network: N%`). The connection card shows the percentage,
  a progress bar, and notices when a cold first fetch may take up to 10
  minutes instead of leaving a bare Connecting pill.
- **Raw-only protocols say so in the profile form.** Selecting WireGuard,
  Hysteria 2 or TUIC without a Raw outbound JSON entry now shows an inline
  hint that those form fields do not configure the protocol and raw JSON is
  required; backend validation continues to reject the incomplete profile.
- **Retired Plan A/B keys get a migration notice.** A config carrying
  non-empty `sniConfig.plan` or `sniConfig.manualIp` logs a one-time warning
  (and UI log entry) that those modes were removed in beta.15, removes the
  retired keys from `config.json`, and leaves saved IP and decoy-SNI lists
  untouched.

## [1.0.0-beta.17] - 2026-12-20

### Added

- **Native save dialogs.** Backup export, Aether identity export and
  selected-profile export now open the Windows save dialog and write the file
  directly. Cancelling the dialog changes nothing, and browser blob downloads
  are gone.
- **Opt-in SNI auto-scan.** On a spoof-engine connect, NekoGo first probes the
  checked IP/SNI entries the user configured; only when that check fails does
  it scan the checked IP x decoy-SNI matrix and pin the fastest passing pair.
  A failed **Ping & use** runs the same fallback. The toggle and its scheduler
  (startup, network change, daily) are off by default and persisted, and every
  run is recorded in history. Scans never add, remove or rewrite list entries,
  and keep the existing selection when nothing passes.

### Changed

- **Unified appearance.** Connection state now uses one semantic palette
  everywhere (idle slate, connecting amber, connected teal, error muted rose)
  for badges, borders, dots, icons and banners, in light, dark and colored-text
  modes.
- **Unified typography.** One UI font, one monospace font and a five-step size
  scale replace ad-hoc sizes; numeric metrics use tabular figures so live
  values no longer shift width.

### Fixed

- Fullscreen and maximized windows no longer show resize cursors on their
  edges. The title bar disables Wails edge resizing until the window returns to
  normal.

## [1.0.0-beta.16] - 2026-12-20

### Added

- **TLS inspector for SNI rows.** Every IP and decoy-SNI row in SNI Spoofing
  can expand an info panel with the TLS version, handshake time, ALPN,
  certificate issuer/subject and, for failures, a readable failure class
  (timeout, reset, record-header, cert, alert, refused, dns).
- **SNI routing dry-run.** **Preview route** shows the resolved endpoint and
  decoy, config path, engine argv and sanitized config without writing a file
  or starting the engine, with copy buttons for the argv and config.
- **Aether multi-SNI health.** The MASQUE SNI field accepts a comma-separated
  list and forwards it as `--masque-sni name1,name2`; **Check SNI health**
  probes each name on its own and reports per-name results.
- **Aether scan scheduler.** Optional scans run on startup, when the local
  network fingerprint changes (network switch/new address) and once a day
  (03:00). Every run uses the normal scan slot and records trigger-tagged
  history. Ranked scan results, history and **Apply best on connect** are
  available for Aether profiles.
- **Chain exit map.** The Chain tab shows each leg of the live connection
  (tunnel, exit-chain, final) with exit IP, ASN/organization, country,
  latency, packet loss and attempt/success counts.
- **Encrypted WARP/Aether identity transfer.** Identities can be exported to a
  passphrase-encrypted archive (AES-256-GCM with PBKDF2-HMAC-SHA256) and
  imported back. Import validates every staged file before replacing existing
  identities; a wrong passphrase or tampered archive changes nothing.
- **Tor bridge list refresh.** Refresh obfs4/snowflake bridge lines from
  BridgeDB Moat over HTTPS and optional configured HTTPS sources. Lines are
  validated, usable bridges are cached for 6 hours, and the UI shows each
  source's contribution and the cache age.
- **Signed update manifests.** Release assets are verified against
  `nekogo-update-manifest.json` and its detached Ed25519 signature using the
  embedded public key before the GitHub-published SHA-256 digest is trusted;
  releases without a valid manifest are refused. `nekogo-sign` builds and
  signs the manifest, and the release workflow runs it when the signing-key
  secret is configured.
- **Fail-closed kill switch.** Settings ? Security arms a Windows Firewall
  kill switch: outbound traffic is blocked by default while NekoGo's engines
  are allowed, the prior policy is saved before blocking, and the armed state
  persists across crashes/restarts and is reconciled at startup and before
  connect. Explicit Disconnect does not disarm it. **Test** verifies the OS
  firewall state and engine allow rules.
- **Privilege split with elevated helper.** An opt-in Security setting keeps
  the GUI unelevated while TUN/WinDivert and firewall operations go through a
  UAC-elevated helper over a per-launch authenticated named pipe (current-user
  + SYSTEM DACL, 32-byte token, handshake before any operation). The Security
  tab includes a helper/firewall audit trail, newest first.
- **Memory trimming while minimized.** After the configured delay (default
  5 minutes) in the tray/minimized state, NekoGo trims the backend log buffer,
  runs GC/working-set trimming, suspends frontend pollers and drops chart
  buffers; restoring resumes them. About shows working set, private bytes,
  heap, log-buffer entries and the last trim's before/after.
- **Virtualized long lists.** Profile lists build DOM rows only near the
  viewport, so 1000+ profiles stay responsive. The log viewer keeps the full
  filtered buffer in memory while rendering only visible rows (hover shows the
  full line), and the backend log buffer is capped during memory trims.
- **Overlapped connect preparation.** Profile validation/resolution and
  best-endpoint application overlap the background orphan-core scan; staged
  timings (prepare, kill-switch arm, orphan-scan wait, engine start, mode
  sync, persist) are shown under the connection card.
- **Local control CLI.** `nekogo-cli.exe` (built by `build.bat`, installed
  beside the GUI and published with releases) talks to the running GUI over
  an authenticated per-user named pipe using the token in
  `%APPDATA%\NekoGo\control-token`: `connect [id]`, `disconnect`,
  `status [--json]`, `switch <id>` and `scan [id]`.

### Changed

- **Secrets encrypted at rest with DPAPI.** Profile UUID/password values,
  subscription URLs and Aether `Command` values are sealed with Windows DPAPI
  (`dpapi1:` prefix) when saved. Existing plaintext configs are migrated
  transparently on load and sealed on the next save.
- **Fork updates require the signed manifest.** `nekogo.exe` and
  `nekogo_core.exe` updates must match both the signed manifest and the
  published GitHub digest.

## [1.0.0-beta.15] - 2026-12-18

### Changed

- **SNI Spoofing has one mode again.** The Plan A/Plan B switch, the manual
  endpoint field and the Plan A scan/render paths are gone. The tab always
  uses its saved IP pool and decoy-SNI list: checked entries are handed to the
  engine and a star picks the primary. Obsolete `plan`/`manualIp` keys in an
  existing config are ignored instead of migrating anything, and the saved
  lists are left untouched. The old `LastIP` read-out is removed as well.
- **Per-row "Ping & use" on both SNI lists.** Each IP row can probe itself
  against the pinned decoy SNI; a passing handshake checks the row and makes
  it the primary endpoint. Each decoy-SNI row resolves its address over DoH,
  probes that address with the same split-ClientHello handshake, and when it
  passes adds the address to the IP pool and selects both as primary. A failed
  probe stamps the failure on the row but leaves the current primary alone.
  Probes share the scanner's one-at-a-time guard, and DoH lookups still run
  only on this explicit action, never at connect time.
- **New bindings.** `SpoofPingAndUseIP` and `SpoofPingAndUseSNI` are exposed to
  the frontend for the per-row action.

## [1.0.0-beta.14] - 2026-12-16

### Fixed

- **Aether settings line up with their labels.** A note paragraph inside the
  shared profile grid took only the label column, so every field after it —
  Aether protocol, transport, obfuscation, Psiphon, Tor, address, port, IP
  version — slid one cell over and rendered its label on the right and its
  control on the left. Notes now span both columns, which fixes the Aether
  editor in Proxies and any other grid that carries a hint.
- **SNI Spoofing defaults refreshed.** The curated edge list now has one
  verified address per official Cloudflare range (twelve of the fifteen
  answered from a filtered Iranian network; the three throttled ranges stay
  listed for other networks), and the decoy names no longer include
  `one.one.one.one`, `www.shopify.com` or `www.discord.com`, which fail the
  tab's TLS probe. `www.chess.com`, `www.gitlab.com`, `www.upwork.com`,
  `www.notion.so` and `www.stackexchange.com` replace them after passing
  full-chain validation against every reachable edge. Existing installs keep
  their saved lists; **Reset to defaults** in the SNI Spoofing tab applies the
  new ones.

## [1.0.0-beta.13] - 2026-12-16

### Fixed

- **MASQUE SNI reaches Aether again.** The Aether tab's MASQUE SNI field
  used to be saved but never sent, on the belief that aether 2.3.0 had
  dropped `--masque-sni`. Aether 2.4.0 restored the flag (with
  `www.cloudflare.com` as its default) and 2.5.0 accepts several names, so a
  profile's value is now passed as `--masque-sni` on both HTTP/2 and HTTP/3.
  The field hint and README say so instead of warning that it is ignored.

## [1.0.0-beta.12] - 2026-12-14

### Added

- **Aether 2.5.0.** The bundled engine is Aether 2.5.0, and `build.bat` now
  refreshes a cached `aether-reference\bin` whenever Aether publishes a newer
  tag instead of keeping whatever release it first downloaded, so a build from
  an older tree no longer ships the stale engine. The Updates row **Aether**
  (`psiphon`) already follows `CluvexStudio/Aether`: it installs the new
  `aether.exe` and its `pt\` transports with the published SHA-256 checked,
  keeps a backup, and rolls back if the new engine fails its smoke test. A
  failed version check at build time keeps the local binary, so offline builds
  still work. Aether 2.5.0 reads `pt\psiphon-tunnel-core.exe` from beside the
  engine rather than the current folder, which is the layout NekoGo installs.
- **Farsi (Persian) interface.** Settings → General → Language now lists
  فارسی beside English. Choosing it persists the existing `language: "fa"`
  setting, sets `lang="fa"`, and swaps recognized UI copy through a
  dictionary-driven DOM localizer (`src/i18n.ts`, `src/locales/fa.ts`) that
  keeps following views Vue renders later. Persian keeps the interface
  left-to-right (translated copy only) by default; the new **Keep layout
  left-to-right** toggle in the same section turns that off and mirrors the
  rails, borders, chevrons, search chrome and toggle knobs to RTL. User data,
  logs, code, addresses and unrecognized strings stay as entered, and
  switching back to English restores the exact original text and numbers.
- **Preflight profile validation.** `ProfileForm` and the link-import preview
  now report unsupported protocols/transports, missing credentials, invalid
  REALITY settings and removed xtls flows before the user saves or connects.
  `Connect` runs the same checks before spawning an engine, and a loopback
  profile that dials the local mixed/API port is reported instead of silently
  looping back into the proxy.
- **One-click diagnostics export.** About → Diagnostics writes a zip with a
  readable summary, machine-readable app/OS/WebView2/core facts, redacted
  profiles and subscriptions, recent logs and the last connection error. UUIDs,
  URL credentials, password/token pairs and the user's home path are redacted;
  subscription URLs are reduced to their host. The bundle is opened in Explorer
  from the same card.
- **Repair config.** A confirming Advanced action removes duplicate profiles,
  prunes runtime-state rows whose profile no longer exists, clears an active id
  that points at a deleted profile, drops duplicate/empty proxy groups and
  unreadable subscription records. The profile carrying traffic is never
  removed, and the repair is one durable config write plus a state rewrite.
- **Permanent release notes.** This changelog replaces the release workflow's
  link to a file that did not exist. Tag-triggered releases are published
  (previously they were created as drafts) and their notes come from the
  matching section here, with a commit-range fallback when a section is
  missing.

### Changed

- The SNI Spoofing stats card's **Relaunch as administrator** button now does
  exactly one thing: it relaunches NekoGo elevated. The extra confirmation
  dialog, the disconnect and the profile-resume path were removed from that
  button; the connect-error handoff still asks and resumes as before.
- In Persian RTL the sidebar NekoGo mark and the Settings hero art mirror to
  the left and reserve a text gutter at wide widths, so they no longer overlap
  the title or run off the icon rail when it narrows.

### Security

- The elevated relaunch now quotes arguments the way Windows'
  `CommandLineToArgvW` parses them. The previous code stripped a quote instead
  of escaping it, so a crafted profile id could split the elevated command line
  into extra arguments.
- Imported profile ids are validated (`[A-Za-z0-9._-]`, at most 64 bytes)
  before they are stored or handed to `--connect`; a backup carrying whitespace,
  quotes or a path separator in an id is rejected instead of loaded.
- `config.json`, `state.json`, the log file, diagnostics bundles and the Aether
  identity directory are written `0600`/`0700` instead of world-readable.
  Diagnostics redaction now also covers JSON, `key: value` and `Bearer` secret
  shapes in addition to the existing UUID/URL/query-string rules.

## [1.0.0-beta.11] - 2026-12-08

### Fixed

- Loopback `httpupgrade` links now auto-detect the SNI-spoof engine, matching
  the existing `ws` and `xhttp` rules; the engine already relayed the
  transport.
- A normal direct-domain `xhttp` profile is no longer auto-tagged as spoof:
  only a bare-domain `ws` link keeps the classic auto-tag. The SNI tab's
  manual conversion still works for any eligible transport.
- The old SNI-NekoBox `example.com:443` demo rows are removed during config
  migration, with the legacy file backed up first. A real profile at the same
  address survives.

### Changed

- Dark mode and labelled sidebar icons are the resolved defaults for configs
  that never stored those keys; an explicit saved choice is preserved.
- The legacy seeded REALITY profile was removed from the shipped defaults.

## [1.0.0-beta.10] - 2026-12-05

### Fixed

- About → Version stats no longer read every engine as "unknown": engine
  version queries drain their output pipes after the child exits, wait long
  enough for a cold first spawn, and still accept a banner printed before a
  non-zero exit.
- Unknown version rows retry on a later About visit; known versions stay
  cached until a core is replaced.

### Changed

- Aether profiles show their transport (WG, MASQUE, GOOL, MIM,
  WG-OVER-MASQUE) in the protocol column.
- Removed the "showing 25 most used" note from the server rail.

## [1.0.0-beta.9] - 2026-12-05

### Added

- The tray's **Open Proxies** row opens the Proxies page (it previously had no
  callback).
- The tray Profiles submenu and the right-hand server rail show the 25
  most-used profiles, ranked by successful connects and recency, with the
  active profile pinned.

### Fixed

- Tray and rail ordering stay in sync and update after a connect without a
  reload.

## [1.0.0-beta.8] - 2026-12-05

### Added

- PattNG F&F `finalmask` JSON is preserved on import and rendered for Xray;
  profiles carrying it are routed to the Xray core.
- `xhttp` profiles can auto-detect the SNI-spoof engine when they use a
  loopback endpoint.

## [1.0.0-beta.7] - 2026-12-03

### Added

- Subscription import accepts an optional feed name; an empty name keeps the
  host-as-name behavior.
- Settings → Updates opens from a cached row list instead of probing every
  engine first.

### Fixed

- A relaunched GUI sweeps stale self-update helper executables that a running
  Windows image could not delete.
- Version stats retry only rows cached as unknown.

## [1.0.0-beta.6] - 2026-12-03

### Fixed

- Self-update relaunches through a hidden helper and recovers when the helper
  or staging path is interrupted.
- Added a NekoGo Core update row alongside the engine rows.

## [1.0.0-beta.5] - 2026-12-02

### Changed

- Release packaging includes `WinDivert.dll` for the spoof engine and no
  longer publishes a `nekobox_core.exe` alias.
- Release assets are uploaded for new releases as well as re-runs.

## [1.0.0-beta.4.1] - 2026-12-02

### Fixed

- Xray stays inside the release packages.
- The release workflow validates `VERSION` against the pushed tag, restores
  ignored sing-box build inputs, and invokes NSIS by absolute path.

## [1.0.0-beta.4] - 2026-11-26

### Added

- Version validation and artifact collection in the release workflow.

## [1.0.0-beta.3] - 2026-11-13

### Added

- Advanced-mode Backup & Reset workspace: export/import all data, raw config
  viewer and a two-step reset.
- Advanced-mode profile tools: drag-and-drop grouping, move picker, empty
  groups and "New group…".

## [1.0.0-beta.1] - 2026-10-30

### Added

- First public NekoGo prerelease: sing-box, Xray and mihomo engines, SNI-spoof
  profiles, subscriptions, TUN/system proxy, tray and self-update.
