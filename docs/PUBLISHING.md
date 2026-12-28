# Publishing a NekoGo Release

The in-app Updates panel has exactly eight rows. Each row installs from the
project that publishes its binary or data.

| Row | Source | Asset or data it uses |
| --- | --- | --- |
| GeoIP Database (`geoip`) | `P3TERX/GeoLite.mmdb`, `download` branch via jsDelivr (genuine MaxMind GeoLite2-Country) | `GeoLite2-Country.mmdb` |
| GeoSite Rule-set (`geosite`) | `Loyalsoldier/v2ray-rules-dat` | `geosite.dat` |
| official sing-box (`singbox`) | `SagerNet/sing-box` | `sing-box-<version>-windows-<arch>.zip` |
| Xray (`xray`) | `patterniha/Xray-core` (PattN fork) | `Xray-windows-<arch>.zip` |
| mihomo (`mihomo`) | `MetaCubeX/mihomo` | the STABLE release's exact baseline Windows zip |
| Aether (`psiphon`) | `CluvexStudio/Aether` | `aether-windows-x86_64.zip` |
| Psiphon Servers (`psiphon-servers`) | Psiphon's signed server list | `server_list_compressed`, stored as `psiphon_servers.dat` |
| NekoGo (`nekogo`) | `github.com/xenonama/NekoGo` | exactly `nekogo.exe` |

Names are matched case-insensitively. These rows and the self-update helper
target the Windows release assets; the Linux release archive is a separate
manual-download package and the Linux build reports that automatic updates
are unavailable. The NekoGo row accepts only the raw
`nekogo.exe` asset; setup executables, portable archives, Linux archives,
and similarly named files are not updater assets. There is no separate core updater row and no
legacy GUI-installer row: the bundled sing-box fork travels with the NekoGo
package. Its release asset is named `nekogo_core.exe`, and packages install
that name. The updater still accepts the old `nekobox_core.exe` name from
releases published before the rename, but new releases publish only
`nekogo_core.exe`. Tor is runtime/diagnostics only and has no updater row.

All rows except NekoGo resolve from their own upstream or data sources and
need no assets in the NekoGo release.

## Update behavior

Core and data rows download while the current connection stays up. Applying a
core update disconnects and reconnects only when the exact target image is in
use; an update to an unused image does not interrupt the active profile.

The NekoGo row downloads `nekogo.exe` and requires the release's signed update
manifest (`nekogo-update-manifest.json` plus the detached
`nekogo-update-manifest.json.sig`). The signature is verified with the Ed25519
public key compiled into NekoGo, the asset must be listed with the same
SHA-256 in the signed manifest and (when GitHub publishes one) the GitHub
digest. Releases without a valid manifest, or with a mismatched digest, are
refused. After verification it stages a post-exit helper. After NekoGo exits,
the helper rechecks the staged image's size and hash, replaces the running
executable with a `.bak` backup, and rolls back if replacement or verification
fails. It then relaunches NekoGo, passing `--connect <profile-id>` to reconnect
the prior profile when one was active.

Before a NekoGo release is published, its row reports `UpdateAvail=false` and
`Notes="No NekoGo release published yet."` If the newest release lacks the
exact `nekogo.exe` asset, it reports `UpdateAvail=false` and
`Notes="nekogo.exe is not published in this release"`. The other seven rows
continue to use their independent sources.

## Automated releases

`.github/workflows/release.yml` is the preferred release path. Its `build`
job runs `build.bat --yes` on `windows-latest`, collects the installer,
portable ZIP, updater binaries (`nekogo.exe` and `nekogo_core.exe`), the
control CLI (`nekogo-cli.exe`), and a Windows `SHA256SUMS.txt`, then signs the
release with `go run ./cmd/nekogo-sign` to add
`nekogo-update-manifest.json` and `nekogo-update-manifest.json.sig`, and
uploads a 14-day build artifact. The signing key comes from the
`NEKOGO_UPDATE_SIGNING_KEY` repository secret (32-byte Ed25519 seed as hex);
when it is absent the build still runs but the release is unsigned and NekoGo
refuses it as a self-update. `xray.exe` stays in each package's `bin\` folder
and is not a standalone release asset.

The `build-linux` job runs on `ubuntu-latest`, installs the GTK3/WebKitGTK
development packages, Go, Node.js and Wails3, then runs
`bash script/build-linux.sh`. That script builds the Linux GUI and
`nekogo_core`, SHA-256-verifies the latest Linux engine assets from
`patterniha/Xray-core`, `SagerNet/sing-box`, `MetaCubeX/mihomo` and
`CluvexStudio/Aether`, and uploads the `NekoGo-Linux-v<version>-amd64.tar.gz`
artifact. The `release` job downloads both platform artifacts, regenerates a
combined `SHA256SUMS.txt` covering all Windows and Linux assets (excluding
the manifest, its signature and the checksum file itself), attests provenance,
and publishes the release with Windows and Linux notes. The signed update
manifest continues to describe the Windows assets only; Linux users download
and extract the new archive manually.

`build.bat` downloads a missing `aether.exe` from Aether's latest release and
also replaces a bundled copy that is older than that tag, so the packaged
engine does not lag behind the Updates row; an offline build keeps the local
copy.

1. Run **Actions → NekoGo release → Run workflow** with `publish=false` for a
   manual build test. Download the `nekogo-<version>` and
   `nekogo-linux-<version>` artifacts and inspect them; no release is created.
2. Tag the reviewed commit as `v<VERSION>`. The workflow fails if the tag does
   not exactly match `VERSION`. A tag push builds and publishes the release
   immediately (no draft); versions containing `-` (beta/rc) are marked as
   prereleases automatically.
3. Confirm the published assets, checksums, provenance, and generated notes.
4. Open NekoGo → **Updates → Check** and confirm the new published version.

A manual dispatch with `publish=true` publishes immediately; the `draft` input
is honored only for a manual dispatch, never for a pushed tag.

TODO: the updater rewrite is in progress elsewhere. Reconcile this automation
with its final asset and state behavior before changing updater code or the
Update behavior section above.

## Steps

These manual steps remain a fallback; the workflow also publishes the setup,
portable, updater binaries, checksum, and provenance assets.

1. **Build the release artifacts:**
   ```bat
   build.bat
   ```
   This produces `gui\build\bin\nekogo.exe` and publishes the raw self-update
   asset as `dist\nekogo.exe`. For version `1.0.0-beta.4`, that file sits beside
   `dist\NekoGo-Setup-v1.0.0-beta.4.exe`; the optional portable ZIP may also be
   produced. Neither package is consumed by the Updates panel.

2. **Create a release** on `github.com/xenonama/NekoGo`
   (Releases → Draft a new release).

3. **Upload the required release assets:**
   - `dist\nekogo.exe` (and `dist\nekogo-cli.exe` / the installer, portable
     ZIP and `nekogo_core.exe` for packaged users)
   - `nekogo-update-manifest.json` and `nekogo-update-manifest.json.sig`
     generated with `go run ./cmd/nekogo-sign -key <seed-hex> -version
     <VERSION> -dir <assets-dir> -out <assets-dir>`

   Keep the filename exactly `nekogo.exe`. A release without the signed
   manifest, or with digest mismatches, is refused by the NekoGo updater row.

4. **Tag with the version from `VERSION`:**
   The tag must match the version embedded by `build.bat` (for example,
   `1.0.0-beta.4`). A leading `v` is accepted, so `v1.0.0-beta.4` matches
   `1.0.0-beta.4`. The NekoGo row compares the tag with its link-time
   `appVersion`; unstamped builds fall back to the repository's `VERSION`
   file. A local build ahead of the published tag gets
   `Notes="This build is newer than the published release"`.
   The row reads the newest release via `/releases?per_page=1`, so prereleases
   remain visible; `/releases/latest` would hide them.

5. **Verify:** open NekoGo → Updates → Check. Confirm the eight rows listed
   above and inspect the per-row logs, which use
   `[update:<id>] source=<repo> latest=<tag>` (for example,
   `[update:nekogo] source=xenonama/NekoGo latest=1.0.0-beta.4`).
   A NekoGo update restarts the app to install the raw executable and then
   reconnects the prior profile when applicable.
