package main

import (
	"os"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// "Open Proxies" must exist even when the profile list is empty and must
// dispatch the callback the App wires to the window event.
func TestTrayOpenProxiesAlwaysPresentAndDispatches(t *testing.T) {
	app := application.New(application.Options{Name: "NekoGo-test"})
	called := false
	tray := SetupTray(app, TrayCallbacks{OnOpenProfiles: func() { called = true }}, nil)
	if item := tray.servers.FindByLabel("Open Proxies"); item == nil {
		t.Fatal("Open Proxies missing from an empty Profiles submenu")
	}
	if !tray.invoke(trayOpenProfiles, "") {
		t.Fatal("tray rejected Open Proxies")
	}
	if !called {
		t.Fatal("Open Proxies did not dispatch OnOpenProfiles")
	}
}

// Regression: the tray row existed but main.go never assigned
// OnOpenProfiles, so the click silently did nothing. Keep the wiring (and
// the frontend event) visible to the test.
func TestMainWiresTrayOpenProxies(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"OnOpenProfiles:",
		"window.EmitEvent(trayOpenProxiesEvent)",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("main.go does not wire the tray's Open Proxies row: missing %q", want)
		}
	}
}
