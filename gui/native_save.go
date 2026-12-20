package main

import (
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Native save flow for user-facing exports. The webview renders the app, not
// a browser, so exports must ask the OS where to save through Wails' dialog
// instead of navigating an <a download> blob (which lands in a WebView2
// downloads shelf).

// promptNativeSavePath is a package variable so tests can replace the OS
// dialog with a fixed path or a simulated cancel.
var promptNativeSavePath = func(a *App, title, filename, filterName, filterPattern string) (string, error) {
	var wailsApp *application.App
	if a != nil {
		a.mu.Lock()
		wailsApp = a.wailsApp
		a.mu.Unlock()
	}
	if wailsApp == nil || wailsApp.Dialog == nil {
		return "", fmt.Errorf("native save dialog is unavailable")
	}
	var window application.Window
	if wailsApp.Window != nil {
		window = wailsApp.Window.Current()
		if window == nil {
			if all := wailsApp.Window.GetAll(); len(all) > 0 {
				window = all[0]
			}
		}
	}
	dialog := wailsApp.Dialog.SaveFile()
	dialog.SetOptions(&application.SaveFileDialogOptions{
		Title:                title,
		Filename:             filename,
		CanCreateDirectories: true,
		Filters: []application.FileFilter{{
			DisplayName: filterName,
			Pattern:     filterPattern,
		}},
		Window: window,
	})
	return dialog.PromptForSingleSelection()
}

// isSaveDialogCancelled reports whether err is the OS dialog's "user closed
// the dialog" result rather than a real failure. Wails surfaces the cfd
// sentinel as a plain error whose text is "cancelled by user" (lower-case
// variants are matched for the other platform dialogs).
func isSaveDialogCancelled(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "cancel")
}

// normalizeSuggestedFilename keeps the default name a single clean filename;
// the destination directory always comes from the native dialog, never from
// the caller.
func normalizeSuggestedFilename(name, fallback string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	name = pathpkg.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return fallback
	}
	return name
}

// saveExportText asks for a destination with the native save dialog and writes
// content there. A cancelled dialog returns ("", nil); write failures are
// reported as errors.
func (a *App) saveExportText(title, suggestedName, filterName, filterPattern, fallbackName, content string) (string, error) {
	name := normalizeSuggestedFilename(suggestedName, fallbackName)
	chosen, err := promptNativeSavePath(a, title, name, filterName, filterPattern)
	if err != nil {
		if isSaveDialogCancelled(err) {
			return "", nil
		}
		return "", err
	}
	chosen = strings.TrimSpace(chosen)
	if chosen == "" {
		return "", nil
	}
	// 0o600: exports can hold credentials (profiles, subscriptions, identity
	// packages), so the new file is private to the user on POSIX systems.
	if err := os.WriteFile(filepath.Clean(chosen), []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("save file: %w", err)
	}
	return chosen, nil
}

// SaveTextFile opens the native save dialog and writes the given text to the
// path the user picks. It returns the chosen path, or "" if the user cancels.
// Used for exporting selected profiles as JSON.
func (a *App) SaveTextFile(suggestedName, content string) (string, error) {
	return a.saveExportText(
		"Save file",
		suggestedName,
		"JSON files (*.json)",
		"*.json",
		"nekogo-export.json",
		content,
	)
}

// SaveAllDataAs builds the full backup JSON and writes it to a destination the
// user chooses in the native save dialog. It returns the saved path, or "" if
// cancelled. Settings and stored data are not modified.
func (a *App) SaveAllDataAs(suggestedName string) (string, error) {
	blob, err := a.ExportAllData()
	if err != nil {
		return "", err
	}
	fallback := "NekoGo-backup-" + time.Now().Format("20060102-150405") + ".json"
	return a.saveExportText(
		"Export NekoGo data",
		suggestedName,
		"JSON files (*.json)",
		"*.json",
		fallback,
		blob,
	)
}

// SaveAetherIdentityAs encrypts the WARP/Aether identity folder and writes the
// base64 package to a destination the user chooses in the native save dialog.
// It returns the saved path, or "" if cancelled.
func (a *App) SaveAetherIdentityAs(passphrase, suggestedName string) (string, error) {
	blob, err := a.AetherExportIdentity(passphrase)
	if err != nil {
		return "", err
	}
	fallback := "nekogo-aether-identity-" + time.Now().Format("2006-01-02") + ".nekogo-aether"
	return a.saveExportText(
		"Export encrypted Aether identity",
		suggestedName,
		"NekoGo Aether identity (*.nekogo-aether)",
		"*.nekogo-aether",
		fallback,
		blob,
	)
}
