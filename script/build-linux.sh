#!/usr/bin/env bash
# Build the portable NekoGo Linux x86_64 release archive.
#
# This script is meant to run on Ubuntu (GitHub Actions ubuntu-latest or a
# comparable Linux machine). It builds the Wails3 GUI with CGO/GTK3, builds
# nekogo_core, downloads the official Linux engines with SHA-256 verification,
# and packages everything under one top-level folder:
#
#   dist/NekoGo-Linux-v<version>-amd64.tar.gz
#
# Required tools: go, node, npm, gcc, curl, tar, unzip, gzip, sha256sum,
# python3. The Wails3 CLI is optional (bindings are committed).

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="$(tr -d '\r\n[:space:]' < "$ROOT/VERSION")"
if [[ -z "$VERSION" ]]; then
  echo "ERROR: VERSION is empty" >&2
  exit 1
fi
if [[ "$(uname -s)" != "Linux" ]]; then
  echo "ERROR: script/build-linux.sh must be run on Linux" >&2
  exit 1
fi
case "$(uname -m)" in
  x86_64|amd64) ;;
  *) echo "ERROR: only Linux x86_64 is supported (found $(uname -m))" >&2; exit 1 ;;
esac

for tool in go node npm gcc curl tar unzip gzip sha256sum python3 od install; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "ERROR: required tool not found: $tool" >&2
    exit 1
  fi
done

WORK="$ROOT/dist/linux-build"
STAGE_PARENT="$WORK/package"
PKG_NAME="NekoGo-Linux-v${VERSION}-amd64"
STAGE="$STAGE_PARENT/$PKG_NAME"
BIN="$STAGE/bin"
DL="$WORK/downloads"
EXTRACT="$WORK/extract"
DIST_DIR="$ROOT/dist"
FINAL_ARCHIVE="$DIST_DIR/${PKG_NAME}.tar.gz"

rm -rf "$WORK"
mkdir -p "$DL" "$EXTRACT" "$BIN/pt" "$DIST_DIR"
mkdir -p "$STAGE/licenses/xray" "$STAGE/licenses/sing-box" \
  "$STAGE/licenses/mihomo" "$STAGE/licenses/aether"

echo "==> Building NekoGo Linux ${VERSION} (x86_64)"

# ---------------------------------------------------------------------------
# GitHub release asset resolver
# ---------------------------------------------------------------------------
cat > "$WORK/gh_asset.py" <<'PY'
#!/usr/bin/env python3
"""Resolve a GitHub release asset, its download URL and its SHA-256 digest."""
import json
import os
import re
import sys
import urllib.request

repo, pattern = sys.argv[1], sys.argv[2]
api_headers = {
    "User-Agent": "NekoGo-Linux-build",
    "Accept": "application/vnd.github+json",
    "X-GitHub-Api-Version": "2022-11-28",
}
token = (os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN") or "").strip()
if token:
    api_headers["Authorization"] = "Bearer " + token

req = urllib.request.Request(
    "https://api.github.com/repos/%s/releases/latest" % repo,
    headers=api_headers,
)
try:
    with urllib.request.urlopen(req, timeout=60) as resp:
        release = json.load(resp)
except Exception as exc:
    sys.stderr.write("ERROR: GitHub API request failed for %s: %s\n" % (repo, exc))
    sys.exit(1)

assets = release.get("assets") or []
rx = re.compile(pattern)
matches = sorted(
    [a for a in assets if rx.match(a.get("name") or "")],
    key=lambda a: a.get("name") or "",
)
if len(matches) != 1:
    names = ", ".join(a.get("name") or "?" for a in assets)
    sys.stderr.write(
        "ERROR: expected exactly one asset matching %r in %s %s, found %d. Assets: %s\n"
        % (pattern, repo, release.get("tag_name"), len(matches), names)
    )
    sys.exit(1)

asset = matches[0]
name = asset.get("name") or ""
url = asset.get("browser_download_url") or ""
digest = (asset.get("digest") or "").strip().lower()
expected = ""
if digest.startswith("sha256:"):
    candidate = digest.split(":", 1)[1]
    if re.fullmatch(r"[0-9a-f]{64}", candidate):
        expected = candidate

if not expected:
    # Older GitHub API responses may omit the asset digest. Fall back to the
    # release's published checksum sidecar and still require SHA-256.
    by_name = {a.get("name"): a for a in assets if a.get("name")}

    def sidecar_text(candidate):
        side = by_name.get(candidate)
        if not side or not side.get("browser_download_url"):
            return None
        sreq = urllib.request.Request(
            side["browser_download_url"],
            headers={
                "User-Agent": "NekoGo-Linux-build",
                "Accept": "application/octet-stream",
            },
        )
        with urllib.request.urlopen(sreq, timeout=60) as resp:
            return resp.read().decode("utf-8", "replace")

    for sidecar in (
        name + ".sha256",
        name + ".dgst",
        "SHA256SUMS.txt",
        "SHA256SUMS",
    ):
        try:
            text = sidecar_text(sidecar)
        except Exception as exc:
            sys.stderr.write("WARN: could not read %s sidecar: %s\n" % (sidecar, exc))
            continue
        if text is None:
            continue
        if sidecar in ("SHA256SUMS.txt", "SHA256SUMS"):
            for line in text.splitlines():
                m = re.search(r"([0-9a-fA-F]{64})\s+\*?(\S+)\s*$", line.strip())
                if m and m.group(2).lstrip("./") == name:
                    expected = m.group(1).lower()
                    break
        elif sidecar.endswith(".dgst"):
            for line in text.splitlines():
                if "SHA2-256" in line.upper():
                    m = re.search(r"([0-9a-fA-F]{64})", line)
                    if m:
                        expected = m.group(1).lower()
                        break
            if not expected:
                m = re.search(r"([0-9a-fA-F]{64})", text)
                if m:
                    expected = m.group(1).lower()
        else:
            m = re.search(r"([0-9a-fA-F]{64})", text)
            if m:
                expected = m.group(1).lower()
        if expected:
            break

if not re.fullmatch(r"[0-9a-f]{64}", expected or ""):
    sys.stderr.write(
        "ERROR: no SHA-256 digest published for %s in %s %s; refusing an unverified download\n"
        % (name, repo, release.get("tag_name"))
    )
    sys.exit(1)
if not url:
    sys.stderr.write("ERROR: asset %s has no download URL\n" % name)
    sys.exit(1)

print("\t".join([release.get("tag_name") or "", name, url, expected]))
PY

FETCH_TAG=""
FETCH_NAME=""
FETCH_FILE=""

fetch_asset() {
  local repo="$1" pattern="$2" destdir="$3" label="$4"
  local meta tag name url sha got dest
  mkdir -p "$destdir"
  if ! meta="$(python3 "$WORK/gh_asset.py" "$repo" "$pattern")"; then
    echo "ERROR: could not resolve $label asset from $repo" >&2
    exit 1
  fi
  IFS=$'\t' read -r tag name url sha <<< "$meta"
  if [[ -z "$name" || -z "$url" || -z "$sha" ]]; then
    echo "ERROR: incomplete GitHub asset metadata for $label" >&2
    exit 1
  fi
  dest="$destdir/$name"
  echo "  [fetch] $label ${tag}: $name"
  curl -fL --retry 5 --retry-delay 3 --retry-all-errors \
    --connect-timeout 30 --max-time 1800 --silent --show-error \
    -o "$dest" "$url"
  got="$(sha256sum "$dest" | awk '{print $1}')"
  if [[ "$got" != "$sha" ]]; then
    echo "ERROR: SHA-256 mismatch for $name" >&2
    echo "  expected: $sha" >&2
    echo "  got:      $got" >&2
    exit 1
  fi
  echo "  [ok] SHA-256 verified: $sha"
  FETCH_TAG="$tag"
  FETCH_NAME="$name"
  FETCH_FILE="$dest"
}

first_file() {
  local dir="$1" name="$2"
  find "$dir" -type f -name "$name" -print -quit 2>/dev/null || true
}

copy_upstream_license() {
  local src="$1" dest="$2" label="$3" found=0 f path
  mkdir -p "$dest"
  for f in LICENSE LICENSE.txt LICENSE.md COPYING COPYING.txt; do
    path="$(find "$src" -maxdepth 4 -type f -iname "$f" -print -quit 2>/dev/null || true)"
    if [[ -n "$path" ]]; then
      cp "$path" "$dest/$f"
      found=1
    fi
  done
  for f in README.md README.txt README; do
    path="$(find "$src" -maxdepth 3 -type f -iname "$f" -print -quit 2>/dev/null || true)"
    if [[ -n "$path" ]]; then
      cp "$path" "$dest/$f"
      found=1
    fi
  done
  if [[ "$found" -ne 1 ]]; then
    echo "ERROR: no license/readme file found in the $label archive" >&2
    exit 1
  fi
}

# ---------------------------------------------------------------------------
# 1. Core: C launcher stub + nekogo_core
# ---------------------------------------------------------------------------
echo "==> [1/6] Building nekogo_core"
# server_linux.go embeds core/server/elevated_resolvctl at compile time.
gcc -O2 -Wall -Wextra \
  -o "$ROOT/core/server/elevated_resolvctl" \
  "$ROOT/core/server/stub/elevated_resolvctl.c"
chmod 0755 "$ROOT/core/server/elevated_resolvctl"

CORE_TAGS="with_clash_api,with_gvisor,with_quic,with_wireguard,with_utls,with_dhcp,with_shadowtls,with_grpc,with_acme,with_awg,with_tailscale,with_naive,with_purego"
mkdir -p "$ROOT/gui/build/bin"
(
  cd "$ROOT/core/server"
  CGO_ENABLED=1 go build -trimpath \
    -ldflags="-s -w -checklinkname=0 -X internal/godebug.defaultGODEBUG=multipathtcp=0 -X github.com/sagernet/sing-box/constant.Version=${VERSION}" \
    -tags "$CORE_TAGS" \
    -o "$ROOT/gui/build/bin/nekogo_core" .
)
if [[ ! -s "$ROOT/gui/build/bin/nekogo_core" ]]; then
  echo "ERROR: nekogo_core was not produced" >&2
  exit 1
fi
echo "  [ok] nekogo_core"

# ---------------------------------------------------------------------------
# 2. Frontend + Wails3 GUI
# ---------------------------------------------------------------------------
echo "==> [2/6] Building frontend and GUI"
if command -v wails3 >/dev/null 2>&1; then
  if ! (cd "$ROOT/gui" && wails3 generate bindings -ts); then
    echo "  [warn] wails3 generate bindings failed; using the committed bindings" >&2
  fi
else
  echo "  [warn] wails3 not found on PATH; using the committed TypeScript bindings" >&2
fi
(
  cd "$ROOT/gui/frontend"
  npm ci --no-audit --no-fund
  npm run build
)
if [[ ! -f "$ROOT/gui/frontend/dist/index.html" ]]; then
  echo "ERROR: frontend dist/index.html was not produced" >&2
  exit 1
fi
(
  cd "$ROOT/gui"
  CGO_ENABLED=1 go build -trimpath \
    -tags "gtk3,production" \
    -ldflags="-s -w -X main.appVersion=${VERSION}" \
    -o "$ROOT/gui/build/bin/nekogo" .
)
if [[ ! -s "$ROOT/gui/build/bin/nekogo" ]]; then
  echo "ERROR: nekogo GUI binary was not produced" >&2
  exit 1
fi
echo "  [ok] nekogo GUI"

# ---------------------------------------------------------------------------
# 3. Engine downloads (resolved from each project's latest official release)
# ---------------------------------------------------------------------------
echo "==> [3/6] Downloading Linux engines"

fetch_asset "patterniha/Xray-core" '^Xray-linux-64\.zip$' "$DL/xray" "Xray-core (patterniha)"
XRAY_TAG="$FETCH_TAG"
XRAY_ARCHIVE="$FETCH_FILE"

fetch_asset "SagerNet/sing-box" '^sing-box-[0-9.]+-linux-amd64\.tar\.gz$' "$DL/sing-box" "sing-box"
SINGBOX_TAG="$FETCH_TAG"
SINGBOX_ARCHIVE="$FETCH_FILE"

fetch_asset "MetaCubeX/mihomo" '^mihomo-linux-amd64-v1-v[0-9.]+\.gz$' "$DL/mihomo" "mihomo"
MIHOMO_TAG="$FETCH_TAG"
MIHOMO_ARCHIVE="$FETCH_FILE"

fetch_asset "CluvexStudio/Aether" '^aether-linux-x86_64\.tar\.gz$' "$DL/aether" "Aether"
AETHER_TAG="$FETCH_TAG"
AETHER_ARCHIVE="$FETCH_FILE"

# ---------------------------------------------------------------------------
# 4. Extract and stage engines + upstream licenses
# ---------------------------------------------------------------------------
echo "==> [4/6] Staging engines and licenses"

# Xray (zip)
mkdir -p "$EXTRACT/xray"
unzip -q -o "$XRAY_ARCHIVE" -d "$EXTRACT/xray"
xray_bin="$(first_file "$EXTRACT/xray" "xray")"
if [[ -z "$xray_bin" ]]; then
  echo "ERROR: xray binary not found in $XRAY_ARCHIVE" >&2
  exit 1
fi
install -m 0755 "$xray_bin" "$BIN/xray"
for datafile in geoip.dat geosite.dat; do
  data_path="$(first_file "$EXTRACT/xray" "$datafile")"
  if [[ -n "$data_path" ]]; then
    install -m 0644 "$data_path" "$BIN/$datafile"
  else
    echo "  [warn] $datafile not found in the Xray archive" >&2
  fi
done
copy_upstream_license "$EXTRACT/xray" "$STAGE/licenses/xray" "Xray-core"

# Official sing-box (tar.gz)
mkdir -p "$EXTRACT/sing-box"
tar -xzf "$SINGBOX_ARCHIVE" -C "$EXTRACT/sing-box"
singbox_bin="$(first_file "$EXTRACT/sing-box" "sing-box")"
if [[ -z "$singbox_bin" ]]; then
  echo "ERROR: sing-box binary not found in $SINGBOX_ARCHIVE" >&2
  exit 1
fi
install -m 0755 "$singbox_bin" "$BIN/sing-box"
cronet_lib="$(first_file "$EXTRACT/sing-box" "libcronet.so")"
if [[ -n "$cronet_lib" ]]; then
  install -m 0755 "$cronet_lib" "$BIN/libcronet.so"
  echo "  [ok] libcronet.so staged beside sing-box"
else
  echo "  [info] no libcronet.so in the sing-box archive"
fi
copy_upstream_license "$EXTRACT/sing-box" "$STAGE/licenses/sing-box" "sing-box"

# mihomo (gzip-compressed single binary)
mkdir -p "$EXTRACT/mihomo"
gzip -dc "$MIHOMO_ARCHIVE" > "$BIN/mihomo"
chmod 0755 "$BIN/mihomo"
# The gzip asset contains only the binary; fetch the matching upstream license.
if ! curl -fL --retry 5 --retry-delay 3 --connect-timeout 30 --max-time 120 \
  --silent --show-error \
  -o "$STAGE/licenses/mihomo/LICENSE" \
  "https://raw.githubusercontent.com/MetaCubeX/mihomo/${MIHOMO_TAG}/LICENSE"; then
  echo "  [warn] could not fetch the mihomo LICENSE file; writing a source notice instead" >&2
  rm -f "$STAGE/licenses/mihomo/LICENSE"
  cat > "$STAGE/licenses/mihomo/NOTICE.txt" <<EOF
mihomo is published by MetaCubeX at https://github.com/MetaCubeX/mihomo
Version: ${MIHOMO_TAG}
See the upstream repository for the project's license terms.
EOF
fi

# Aether + pluggable transports (tar.gz)
mkdir -p "$EXTRACT/aether"
tar -xzf "$AETHER_ARCHIVE" -C "$EXTRACT/aether"
aether_bin="$(first_file "$EXTRACT/aether" "aether")"
lyrebird_bin="$(first_file "$EXTRACT/aether" "lyrebird")"
psiphon_bin="$(first_file "$EXTRACT/aether" "psiphon-tunnel-core")"
if [[ -z "$aether_bin" ]]; then
  echo "ERROR: aether binary not found in $AETHER_ARCHIVE" >&2
  exit 1
fi
if [[ -z "$lyrebird_bin" || -z "$psiphon_bin" ]]; then
  echo "ERROR: Aether pt/ transports not found in $AETHER_ARCHIVE (lyrebird=$lyrebird_bin psiphon=$psiphon_bin)" >&2
  exit 1
fi
install -m 0755 "$aether_bin" "$BIN/aether"
install -m 0755 "$lyrebird_bin" "$BIN/pt/lyrebird"
install -m 0755 "$psiphon_bin" "$BIN/pt/psiphon-tunnel-core"

aether_licenses="$(find "$EXTRACT/aether" -type d -name LICENSES -print -quit 2>/dev/null || true)"
if [[ -n "$aether_licenses" ]]; then
  cp -a "$aether_licenses/." "$STAGE/licenses/aether/"
else
  copy_upstream_license "$EXTRACT/aether" "$STAGE/licenses/aether" "Aether"
fi
for f in LICENSE LICENSE.txt COPYING; do
  root_license="$(find "$EXTRACT/aether" -maxdepth 2 -type f -iname "$f" -print -quit 2>/dev/null || true)"
  if [[ -n "$root_license" && ! -e "$STAGE/licenses/aether/$f" ]]; then
    cp "$root_license" "$STAGE/licenses/aether/$f"
  fi
done

# ---------------------------------------------------------------------------
# 5. GeoLite2 database + package metadata
# ---------------------------------------------------------------------------
echo "==> [5/6] Staging GeoIP database, metadata and README"
GEOLITE_SRC="$ROOT/gui/assets/GeoLite2-Country.mmdb"
if [[ -f "$GEOLITE_SRC" ]]; then
  install -m 0644 "$GEOLITE_SRC" "$BIN/GeoLite2-Country.mmdb"
  echo "  [ok] GeoLite2-Country.mmdb copied from gui/assets"
else
  echo "  [info] GeoLite2-Country.mmdb not present locally; downloading from P3TERX/GeoLite.mmdb"
  if curl -fL --retry 3 --retry-delay 3 --connect-timeout 20 --max-time 180 \
    --silent --show-error \
    -o "$WORK/GeoLite2-Country.mmdb" \
    "https://cdn.jsdelivr.net/gh/P3TERX/GeoLite.mmdb@download/GeoLite2-Country.mmdb"; then
    install -m 0644 "$WORK/GeoLite2-Country.mmdb" "$BIN/GeoLite2-Country.mmdb"
    echo "  [ok] GeoLite2-Country.mmdb downloaded"
  else
    rm -f "$WORK/GeoLite2-Country.mmdb"
    echo "  [warn] GeoLite2-Country.mmdb download failed; country detection will be disabled" >&2
  fi
fi

cat > "$STAGE/licenses/GeoLite2-NOTICE.txt" <<'EOF'
GeoLite2-Country.mmdb (when included) is distributed by P3TERX/GeoLite.mmdb
(https://github.com/P3TERX/GeoLite.mmdb) and contains GeoLite2 data created
by MaxMind, available from https://www.maxmind.com. Use of GeoLite2 data is
subject to MaxMind's GeoLite2 End User License Agreement and attribution
requirements: https://www.maxmind.com/en/geolite2/eula
EOF

install -m 0755 "$ROOT/gui/build/bin/nekogo" "$STAGE/nekogo"
install -m 0755 "$ROOT/gui/build/bin/nekogo_core" "$BIN/nekogo_core"
install -m 0644 "$ROOT/README.md" "$STAGE/README.md"
install -m 0644 "$ROOT/LICENSE" "$STAGE/LICENSE"

cat > "$STAGE/README-LINUX.txt" <<'EOF'
NekoGo Linux x86_64 - quick start
=================================

This archive contains the NekoGo GUI and bundled engines in one portable
folder. NekoGo stores its configuration in ~/.config/nekogo.

Quick start
-----------
1. Extract the archive and enter the NekoGo-Linux-v... folder.
2. Install the GTK3 and WebKitGTK 4.1 runtime libraries used by the Wails3 GUI.
   Debian/Ubuntu:
     sudo apt-get install libgtk-3-0 libwebkit2gtk-4.1-0
   On Ubuntu 24.04+ the GTK3 runtime package may be named libgtk-3-0t64.
   Fedora: sudo dnf install gtk3 webkit2gtk4.1
   Arch:   sudo pacman -S gtk3 webkit2gtk-4.1
3. Run ./nekogo from this folder. Keep bin/ next to the nekogo binary so the
   engines are found.

Bundled layout
--------------
  nekogo                         Wails3 + Vue GUI
  bin/nekogo_core                NekoGo Core (sing-box fork with NekoBox RPC)
  bin/xray                       Xray-core from patterniha/Xray-core
  bin/geoip.dat, bin/geosite.dat Xray routing data
  bin/sing-box (+ libcronet.so)  Official SagerNet sing-box CLI
  bin/mihomo                     Clash Meta / mihomo core
  bin/aether                     CluvexStudio Aether engine
  bin/pt/lyrebird                Aether pluggable transport
  bin/pt/psiphon-tunnel-core     Aether Psiphon transport
  bin/GeoLite2-Country.mmdb      GeoLite2 country database (when present)
  licenses/                      Upstream license notices
  README.md, LICENSE             NekoGo documentation and GPL-3.0 license

Not available in the Linux build
--------------------------------
The following features depend on Windows APIs and are not available on Linux:
- Elevated helper/admin elevation, the TUN helper/privilege split and the
  Windows TUN service integration.
- System proxy control, autostart, and the Windows Firewall kill switch.
- DPAPI credential encryption. Without DPAPI, credentials stay in the config
  directory as plaintext instead of Windows user-scoped encryption.
- The named-pipe control server and nekogo-cli client, and the Windows
  self-update helper/update manifest flow. The in-app Updates rows resolve
  Windows assets and do not install Linux packages; update this extracted
  archive manually from a new GitHub release.
- SNI spoofing (sni-spoof) uses WinDivert and is Windows-only.
- Naive outbound support is omitted from the Linux nekogo_core build
  (compiled without with_naive_outbound); the other engines and protocols
  remain available.

Attribution
-----------
NekoGo is a fork of NekoBox with a new Go/Wails3/Vue GUI. Xray support is
built on patterniha/Xray-core (the PattN fork), by patterniha/PattN and
patterniha/Xray-core. The other engines come from SagerNet/sing-box,
MetaCubeX/mihomo and CluvexStudio/Aether; see licenses/ for their notices.
GeoLite2-Country.mmdb, when included, comes from P3TERX/GeoLite.mmdb
(MaxMind GeoLite2 data; see MaxMind's GeoLite2 attribution and license terms).
EOF
chmod 0644 "$STAGE/README-LINUX.txt"

# ---------------------------------------------------------------------------
# 6. Verify required binaries and package the archive
# ---------------------------------------------------------------------------
echo "==> [6/6] Verifying and packaging"

require_elf() {
  local f="$1"
  if [[ ! -s "$f" ]]; then
    echo "ERROR: required binary is missing or empty: $f" >&2
    exit 1
  fi
  chmod 0755 "$f"
  local magic
  magic="$(head -c 4 "$f" | od -An -tx1 | tr -d ' \n')"
  if [[ "$magic" != "7f454c46" ]]; then
    echo "ERROR: $f is not an ELF binary (magic=$magic)" >&2
    exit 1
  fi
}

for required in \
  "$STAGE/nekogo" \
  "$BIN/nekogo_core" \
  "$BIN/xray" \
  "$BIN/sing-box" \
  "$BIN/mihomo" \
  "$BIN/aether" \
  "$BIN/pt/lyrebird" \
  "$BIN/pt/psiphon-tunnel-core"; do
  require_elf "$required"
done
if [[ -f "$BIN/libcronet.so" ]]; then
  chmod 0755 "$BIN/libcronet.so"
fi
for required in "$BIN/xray" "$BIN/sing-box" "$BIN/mihomo" "$BIN/aether"; do
  if [[ ! -x "$required" ]]; then
    echo "ERROR: required binary is not executable: $required" >&2
    exit 1
  fi
done
for required in \
  "$STAGE/README.md" \
  "$STAGE/LICENSE" \
  "$STAGE/README-LINUX.txt" \
  "$BIN/geoip.dat" \
  "$BIN/geosite.dat"; do
  if [[ ! -s "$required" ]]; then
    echo "ERROR: required package file is missing: $required" >&2
    exit 1
  fi
done

rm -f "$FINAL_ARCHIVE"
tar -czf "$FINAL_ARCHIVE" -C "$STAGE_PARENT" "$PKG_NAME"

echo
echo "Linux package built:"
echo "  $FINAL_ARCHIVE"
sha256sum "$FINAL_ARCHIVE"
echo "Archive top-level contents:"
tar -tzf "$FINAL_ARCHIVE" | sed -n '1,40p'
echo
echo "Versions: Xray=${XRAY_TAG} sing-box=${SINGBOX_TAG} mihomo=${MIHOMO_TAG} Aether=${AETHER_TAG}"
echo "BUILD OK"
