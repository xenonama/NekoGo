# NekoGo Build Notes

## sing-box build tags
nekogo_core must be compiled with these tags (matching build.bat step 1):
with_clash_api, with_gvisor, with_quic, with_wireguard, with_utls, with_dhcp,
with_shadowtls, with_grpc, with_acme, with_awg, with_tailscale, with_naive,
with_naive_outbound, with_purego

The Linux build (`script/build-linux.sh`) uses the same tag list except
`with_naive_outbound` is intentionally omitted. Naive inbound/QUIC pieces stay
included, while Naive outbound falls back to
`third_party/sing-box/include/naive_outbound_stub.go` and is unavailable in
the Linux `nekogo_core`. Document this reduced support in the Linux package
notes instead of assuming Windows protocol parity.

Linux core build prerequisites:
- Compile `core/server/stub/elevated_resolvctl.c` to
  `core/server/elevated_resolvctl` before `go build`; `server_linux.go`
  embeds that file with `//go:embed elevated_resolvctl`.
- The Wails3 GUI build needs CGO, build tags `gtk3,production`, and the
  pkg-config packages `gtk+-3.0`, `webkit2gtk-4.1`, `gdk-3.0`, plus `x11` for
  the global shortcut. On Ubuntu install
  `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev libsoup-3.0-dev libglib2.0-dev libx11-dev`.
- The frontend (`gui/frontend/dist`) must be built before the GUI `go build`
  because `gui/main.go` embeds it.

## Required ldflags for sing-box
-checklinkname=0 -X internal/godebug.defaultGODEBUG=multipathtcp=0

## CGO
CGO_ENABLED=1

## Regenerating Thrift stubs
The core RPC interface is defined in core/server/gen/libcore.thrift.
When it changes:
  1. Install apache thrift compiler 0.24+.
  2. From core/server/gen/, run: bash update_libs.sh
  3. Copy the three generated Go files into gui/thriftgen/:
       libcore.go
       libcore-consts.go
       GoUnusedProtection__.go
  4. In each of those three files, change the package name from "gen" to "thriftgen".
  5. Run: cd gui && go build ./...   (must succeed).

## Cores
- nekogo_core.exe / nekogo_core ? sing-box engine, built from core/server/, talks Thrift on a random localhost port.
- xray.exe / xray ? Xray-core, cloned into xray/ by build.bat or downloaded from patterniha/Xray-core's Linux release, talks gRPC StatsService on 127.0.0.1:10085.

## Linux release build (GitHub Actions)
`script/build-linux.sh` is run by the `build-linux` job in
`.github/workflows/release.yml` on `ubuntu-latest`. Linux compilation is kept
in CI so Windows workstations do not cross-compile GTK/WebKit CGO binaries.
The script downloads Linux engines from each upstream project's latest GitHub
release, verifies the release asset SHA-256 (API digest first, checksum
sidecars as fallback, failing if none is published), stages the engines under
`bin/` with `pt/` for Aether, carries upstream licenses and `README-LINUX.txt`,
and writes `dist/NekoGo-Linux-v<VERSION>-amd64.tar.gz`. Windows-only features
(TUN helper/elevation, system proxy, autostart, kill switch, DPAPI, named-pipe
control server/CLI, WinDivert SNI spoofing, automatic/self updates) are omitted
on Linux and documented in the package README.

## Original Qt build (removed)
The original NekoBox Qt/C++ GUI was removed. Its CMake build tags and ldflags
were migrated to build.bat (see above). The original Qt-specific directories
(src/, res/, cmake/, changelogs/) no longer exist.
