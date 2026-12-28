package main

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend/dist
var distFS embed.FS

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

// Windows replaces this no-op with the post-exit self-update dispatcher. Keep
// the hook here so non-Windows builds retain their normal startup path.
var runSelfUpdateAtStartup = func([]string) (bool, error) { return false, nil }

func run() error {
	// Feature 44: the elevated helper process connects back over its
	// authenticated named pipe and serves privileged requests; it never
	// initialises Wails, config, or the single-instance guard.
	if helperHandled, err := runElevatedHelperIfRequested(os.Args[1:]); err != nil {
		return fmt.Errorf("elevated helper: %w", err)
	} else if helperHandled {
		return nil
	}

	// The update helper must run before the normal single-instance barrier,
	// config, cleanup, or Wails: its parent is still alive and will exit only
	// after this process has published readiness.
	handled, err := runSelfUpdateAtStartup(os.Args[1:])
	if err != nil {
		return fmt.Errorf("self update: %w", err)
	}
	if handled {
		return nil
	}

	// Exclude duplicates before config, core reaping, or proxy recovery. An
	// elevated relaunch only waits for its parent; it takes this same guard.
	instance, err := acquireSingleInstance(singleInstanceScope, os.Args[1:])
	if err != nil {
		return fmt.Errorf("single instance: %w", err)
	}
	if instance == nil {
		return nil
	}
	defer instance.Close()

	// Windows administrator accounts normally start with a UAC-filtered
	// token, so WinDivert (SNI spoofing) and Wintun (TUN) would be refused
	// even though the user is an administrator. Request elevation once at
	// startup before touching config or engines; the elevated child waits for
	// this process to exit via --wait-for-parent and then takes over. A
	// declined UAC prompt keeps the app running unelevated (Connect still
	// offers RelaunchAsAdmin).
	if autoElevateAtStartup(os.Args[1:]) {
		return nil
	}

	// The self-update helper cannot delete its own running image. Now that
	// this instance owns startup, sweep the copy it left beside the exe.
	if exe, err := os.Executable(); err == nil {
		cleanupStaleSelfUpdateHelpers(filepath.Dir(exe))
	}

	// GC tuning: the GUI idles at ~35 MB RSS (measured) with a 1 s
	// poll, so the default GOGC=100 collects more often than it needs
	// to. A relaxed target trades a little RSS for less GC CPU, and the
	// soft memory limit keeps a runaway allocation from growing
	// without bound (512 MB is ~9x the measured private footprint).
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(512 << 20)

	logCh := make(chan LogEntry, 512)

	store, err := NewConfigStore("")
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	// The tray menu is native UI, so Windows has to be told the theme
	// before it draws one (tray_theme_windows.go).
	applyTrayTheme(store.GetSettings().Theme)

	appSvc := NewApp(store, logCh)

	// HOTFIX (zombie xray): a crashed session leaves xray.exe /
	// nekogo_core.exe holding the ports and blocking the next Connect.
	// Reap strays before the first Connect is possible. Conservative by
	// construction (bin-dir + dead-parent checks inside); never fails
	// startup — failures degrade to a [startup] log line.
	//
	// The scan spawns wmic + tasklist (~420 ms measured), so it runs in
	// the background: the window appears immediately. Connect waits for
	// the scan (bounded, see App.waitOrphanScan), so a stray core can
	// still never hold a port into the first Connect.
	// HOTFIX (zombie xray): a crashed session leaves xray.exe /
	// nekogo_core.exe holding the ports and blocking the next Connect.
	// Reap strays before the first Connect is possible. Conservative by
	// construction (bin-dir + dead-parent checks inside); never fails
	// startup — failures degrade to a [startup] log line.
	//
	// The scan spawns wmic + tasklist (~420 ms measured), so it runs in
	// the background: the window appears immediately. Connect waits for
	// the scan (bounded, see App.waitOrphanScan), so a stray core can
	// still never hold a port into the first Connect.
	orphanScanDone := make(chan struct{})
	appSvc.setOrphanScanDone(orphanScanDone)
	if exe, err := os.Executable(); err == nil {
		go func() {
			defer close(orphanScanDone)
			cleanupOrphanCores(logCh, filepath.Dir(exe))
		}()
	} else {
		close(orphanScanDone)
	}

	// Crash recovery for the GUI-side system proxy: if our marker file
	// exists, a previous session died with the OS proxy set. Clear it
	// best-effort before any Connect. Only acts when the marker exists.
	cleanupStaleSysproxy()

	// An elevated run leaves aether's identity files owned by
	// Administrators (aether hardens their DACL), which a later
	// unelevated connect cannot open. Repair them while we hold the
	// elevated token; when unelevated and a file is still locked, move
	// the locked files aside so the engine provisions a fresh accessible
	// identity instead of asking the user to relaunch as administrator.
	if backup, locked, prepErr := prepareAetherIdentityDir(aetherWorkDir()); prepErr != nil {
		appSvc.emitLog("aether", "warn", fmt.Sprintf("Aether identity folder preparation failed: %v", prepErr))
	} else if len(locked) > 0 {
		if backup != "" {
			appSvc.emitLog("aether", "warn", fmt.Sprintf("Aether identity file(s) %s were locked by an elevated run; kept them in %s and continuing with a fresh accessible identity (no administrator relaunch needed)", strings.Join(locked, ", "), backup))
		} else {
			appSvc.emitLog("aether", "warn", fmt.Sprintf("Recovered locked Aether identity file(s): %s", strings.Join(locked, ", ")))
		}
	}

	sub, err := fs.Sub(distFS, "frontend/dist")
	if err != nil {
		return fmt.Errorf("frontend dist: %w", err)
	}

	app := application.New(application.Options{
		Name:        "NekoGo",
		Description: "NekoGo — a NekoBox fork with sing-box + Xray cores and a Wails3 GUI",
		Icon:        appIconPNG,
		Services: []application.Service{
			application.NewService(appSvc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(sub),
		},
		OnShutdown: func() {
			appSvc.Shutdown()
		},
	})
	appSvc.AttachWailsApp(app)
	appSvc.StartAetherScheduler()
	appSvc.StartSNIScheduler()
	appSvc.StartCountryMeasurementWorker()
	// Feature 49: authenticated local control pipe (nekogo-cli / --cli).
	ctrlServer := appSvc.startControlServer()
	defer ctrlServer.Close()
	// Feature 43: reconcile the persisted fail-closed kill switch with the
	// OS firewall once the window is up (it can prompt for the helper UAC).
	go appSvc.reconcileKillSwitchOnStartup()

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     "NekoGo",
		Width:     1280,
		Height:    720,
		MinWidth:  940,
		MinHeight: 600,
		URL:       "/",
		// The native caption is off: TitleBar.vue draws the bar and owns
		// dragging and the caption buttons. Frameless keeps WS_THICKFRAME,
		// so edge resizing and Aero Snap still work — the runtime drives
		// both from the frontend.
		Frameless: true,
	})

	installWindowIcons(window)
	instance.watchWindow(window)
	// An older self-update helper starts the new build with SW_HIDE, which
	// Win32 applies to the first ShowWindow and leaves the window invisible.
	// Re-show it once the runtime is ready so that update still recovers.
	selfHealHiddenLaunch(window)

	// CASE A (beta.20): RegisterHook runs synchronously before the
	// framework's internal destroy-listener; event.Cancel() aborts the
	// close so the window can hide to tray instead. On Windows the OS
	// already swallows WM_CLOSE (w32 return 0) and only emits
	// Common.WindowClosing, so Cancel() is sufficient — no native
	// veto needed.
	// Feature 46: a minimize/hide-to-tray schedules a delayed buffer trim;
	// restoring/showing cancels it and tells the frontend to resume pollers.
	window.RegisterHook(events.Common.WindowMinimise, func(event *application.WindowEvent) {
		appSvc.NoteWindowMinimized(true)
	})
	window.RegisterHook(events.Common.WindowHide, func(event *application.WindowEvent) {
		appSvc.NoteWindowMinimized(true)
	})
	window.RegisterHook(events.Common.WindowUnMinimise, func(event *application.WindowEvent) {
		appSvc.NoteWindowMinimized(false)
	})
	window.RegisterHook(events.Common.WindowRestore, func(event *application.WindowEvent) {
		appSvc.NoteWindowMinimized(false)
	})
	// startupShown closes the first time the window is actually shown so the
	// startup --connect / auto-connect waits for the window: relaunch, show,
	// then connect. Without this the connect goroutine could race ahead of
	// the show and leave an elevated relaunch with no visible window while a
	// slow connect runs.
	startupShown := make(chan struct{})
	var startupShownOnce sync.Once
	window.RegisterHook(events.Common.WindowShow, func(event *application.WindowEvent) {
		appSvc.NoteWindowMinimized(false)
		startupShownOnce.Do(func() { close(startupShown) })
	})

	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		appSvc.emitLog("tray", "info", "[tray] window close intercepted")
		if appSvc.ShouldHideOnClose() {
			appSvc.emitLog("tray", "info", "[tray] closeToTray=true -> hiding")
			event.Cancel()
			window.Hide()
		} else {
			appSvc.emitLog("tray", "info", "[tray] closeToTray=false -> quitting")
		}
	})

	buildTray := func() trayController {
		return SetupTray(app, TrayCallbacks{
			OnShow: func() {
				window.Show()
				window.Focus()
				appSvc.emitLog("tray", "info", "[tray] window shown and focused")
			},
			OnConnect: func() {
				// A Connect is already probing (auto-connect or window):
				// skip instead of queueing a second Start behind it whose
				// stop would kill the just-established core (INT BUG-001).
				if appSvc.IsConnectBusy() {
					appSvc.emitLog("tray", "info", "[tray] connect skipped: connect already in flight")
					return
				}
				id := store.GetSettings().ActiveProfileID
				if id == "" {
					if profiles := store.ListProfiles(); len(profiles) > 0 {
						id = profiles[0].ID
					}
				}
				if id != "" {
					if err := appSvc.Connect(id); err != nil {
						msg := fmt.Sprintf("[tray] ERROR connect: %v", err)
						appSvc.emitLog("tray", "error", msg)
						appSvc.noteError(msg)
					}
				}
			},
			OnDisconnect: func() {
				runTrayDisconnect(appSvc)
			},
			OnSelectProfile: func(id string) {
				// Servers-submenu pick: same guarded path as Connect,
				// but for the chosen id (persists selection first so
				// restart/auto-connect agree with the tray).
				if appSvc.IsConnectBusy() {
					appSvc.emitLog("tray", "info", "[tray] select skipped: connect already in flight")
					return
				}
				if _, ok := store.GetProfile(id); !ok {
					appSvc.emitLog("tray", "error", fmt.Sprintf("[tray] ERROR select: profile %q vanished", id))
					return
				}
				if err := store.SetActiveProfileID(id); err != nil {
					appSvc.emitLog("tray", "error", fmt.Sprintf("[tray] ERROR select persist: %v", err))
					return
				}
				if err := appSvc.Connect(id); err != nil {
					msg := fmt.Sprintf("[tray] ERROR connect: %v", err)
					appSvc.emitLog("tray", "error", msg)
					appSvc.noteError(msg)
				}
			},
			OnOpenProfiles: func() {
				window.Show()
				window.Focus()
				if !window.EmitEvent(trayOpenProxiesEvent) {
					appSvc.emitLog("tray", "warn", "[tray] open profiles event was not delivered")
				}
				appSvc.emitLog("tray", "info", "[tray] window shown on Proxies")
			},
			OnQuit: func() {
				appSvc.Shutdown()
				app.Quit()
			},
		}, logCh)
	}
	// No create-then-hide flash: with closeToTray=false the tray is
	// never built, so no icon appears at all on a fresh launch.
	appSvc.attachTray(setupTrayIfEnabled(appSvc, buildTray))
	appSvc.setTrayBuilder(buildTray)
	// Fill the Servers submenu once at startup (refreshTray keeps it
	// in sync on every connect/disconnect afterwards).
	appSvc.refreshTray()

	// Elevated-child resume / auto-connect: wait until the window runtime
	// is ready and the window has been shown before attempting the
	// connect. An elevated relaunch (Aether/TUN setup can take many
	// seconds) used to run Connect synchronously before app.Run, so the
	// user sat with no window at all until the connect finished or failed.
	// `--connect <id>` (see ensureElevatedForConnect/RelaunchAsAdmin) takes
	// precedence over the AutoConnect setting; an unknown id is logged,
	// never fatal to startup.
	startupArgs := os.Args[1:]
	var startupConnectOnce sync.Once
	window.RegisterHook(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		startupConnectOnce.Do(func() {
			application.InvokeAsync(func() {
				window.Show()
				go func() {
					// Wait for the window to actually be shown first, with a
					// short fallback so a platform that never fires the show
					// event still resumes the connect.
					select {
					case <-startupShown:
					case <-time.After(3 * time.Second):
					}
					runStartupConnect(appSvc, store, startupArgs)
				}()
			})
		})
	})

	return app.Run()
}

// runStartupConnect performs the startup --connect resume or AutoConnect
// once the window is visible. Runs off the UI thread so a slow connect
// never blocks the window event loop.
func runStartupConnect(appSvc *App, store *ConfigStore, args []string) {
	if appSvc == nil || store == nil {
		return
	}
	if connectID := parseConnectArg(args); connectID != "" {
		if _, ok := store.GetProfile(connectID); !ok {
			appSvc.emitLog("gui", "error", fmt.Sprintf("[startup] ERROR elevated resume: profile %q not found", connectID))
		} else if err := appSvc.Connect(connectID); err != nil {
			msg := fmt.Sprintf("[startup] ERROR elevated resume connect: %v", err)
			appSvc.emitLog("gui", "error", msg)
			appSvc.noteError(msg)
		}
	} else if settings := store.GetSettings(); settings.AutoConnect && settings.ActiveProfileID != "" && !hasNoAutoConnectArg(args) {
		if err := appSvc.Connect(settings.ActiveProfileID); err != nil {
			msg := fmt.Sprintf("[startup] ERROR auto-connect: %v", err)
			appSvc.emitLog("gui", "error", msg)
			appSvc.noteError(msg)
		}
	}
}
