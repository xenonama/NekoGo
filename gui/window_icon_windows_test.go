//go:build windows

package main

import "testing"

// TestAppWindowIconsFromCleanICO guards the taskbar/window icon path: the
// window needs distinct, valid 32px and 16px HICONs built from the clean
// multi-size ICO (Wails itself only installs a big icon and leaves the
// taskbar's small icon unset).
func TestAppWindowIconsFromCleanICO(t *testing.T) {
	big, small := appWindowIcons()
	if big == 0 {
		t.Fatal("appWindowIcons returned no large window icon")
	}
	if small == 0 {
		t.Fatal("appWindowIcons returned no small window icon")
	}
	if big == small {
		t.Fatal("large and small window icons share the same HICON handle")
	}
}
