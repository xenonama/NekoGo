//go:build windows

package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/w32"
)

// TestTrayIconConvertsToHICON runs the exact Windows conversion the tray
// uses (PNG bytes -> HICON via CreateIconFromResourceEx). A failure here
// means a blank/missing icon in the notification area.
func TestTrayIconConvertsToHICON(t *testing.T) {
	if len(appIconPNG) == 0 {
		t.Fatal("appIconPNG is empty")
	}
	h, err := w32.CreateSmallHIconFromImage(appIconPNG)
	if err != nil {
		t.Fatalf("CreateSmallHIconFromImage: %v", err)
	}
	if h == 0 {
		t.Fatal("CreateSmallHIconFromImage returned a null handle")
	}
	defer w32.DestroyIcon(h)
}

// TestTrayIconICO is the Windows tray source: a valid multi-image ICO
// that converts to a real HICON (native 16x16 entry, no PNG scaling).
func TestTrayIconICO(t *testing.T) {
	if len(appIconICO) == 0 {
		t.Fatal("appIconICO is empty: gui/app.ico missing or embed broken (rebuild it: go run ./script/png2ico.go -in gui/frontend/src/assets/app.png -out gui/app.ico)")
	}
	// ICO header: reserved(0,0), type(1=ICO), image count.
	if len(appIconICO) < 6 || appIconICO[0] != 0 || appIconICO[1] != 0 || appIconICO[2] != 1 || appIconICO[3] != 0 {
		t.Fatal("appIconICO is not a valid ICO file")
	}
	if n := int(appIconICO[4]) | int(appIconICO[5])<<8; n < 1 {
		t.Fatal("appIconICO contains no images")
	}
	h, err := w32.CreateSmallHIconFromImage(appIconICO)
	if err != nil {
		t.Fatalf("CreateSmallHIconFromImage(ico): %v", err)
	}
	if h == 0 {
		t.Fatal("CreateSmallHIconFromImage(ico) returned a null handle")
	}
	defer w32.DestroyIcon(h)
	t.Logf("tray ico: %d bytes", len(appIconICO))
}
