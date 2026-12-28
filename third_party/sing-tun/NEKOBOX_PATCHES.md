# NekoGo patches to sing-tun

Base: `github.com/qr243vbi/sing-tun v0.9.5-mod1`, vendored here so the
Windows TUN reconnect fix is reproducible from a clean checkout (the core
module replaces `github.com/sagernet/sing-tun` with this directory).

## Windows TUN reconnect (`tun_windows.go`)

Reconnecting in TUN mode tears the old core down and immediately starts a
new one on the same `nekogo_tun` Wintun adapter. A previous instance that
was killed or failed mid-start can leave the adapter present or its routes
behind, and the old lifecycle could then:

- fail on the first leftover default route (`Create` returns
  `ERROR_OBJECT_ALREADY_EXISTS`) before installing the rest;
- leave a partially installed route table behind when `addRouteList`
  failed midway;
- lose the route cleanup entirely if the Wintun adapter removal failed
  during `Close`.

Patches:

- `NativeTun.Start` flushes all routes on the adapter LUID before
  installing the auto-route list.
- `addRouteList` replaces a colliding route once (`Delete` + `Create`),
  and flushes the interface's routes before returning an error so a failed
  start never leaves a blackholing partial table.
- `NativeTun.Close` flushes the adapter's routes before closing the Wintun
  adapter, so cleanup still happens even when adapter removal fails.

The GUI/core side of the fix (wait for complete `Box.Close` during the
Stop RPC and for the child process to exit before reconnect) lives in
`core/server/internal/boxbox/api.go`, `core/server/server.go` and
`gui/singbox_manager.go`.
