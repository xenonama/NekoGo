package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withSavePrompt replaces the native dialog seam for one test.
func withSavePrompt(t *testing.T, fn func(a *App, title, filename, filterName, filterPattern string) (string, error)) {
	t.Helper()
	old := promptNativeSavePath
	promptNativeSavePath = fn
	t.Cleanup(func() { promptNativeSavePath = old })
}

func TestSaveTextFileWritesChosenPath(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "picked.json")
	var gotTitle, gotName, gotFilterName, gotPattern string
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		gotTitle, gotName, gotFilterName, gotPattern = title, filename, filterName, filterPattern
		return dest, nil
	})

	app := &App{}
	path, err := app.SaveTextFile(`..\..\evil/selected profiles.json`, `[{"name":"p"}]`)
	if err != nil {
		t.Fatalf("SaveTextFile = %v, want nil", err)
	}
	if path != dest {
		t.Fatalf("path = %q, want %q", path, dest)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != `[{"name":"p"}]` {
		t.Fatalf("saved content = %q, %v", got, err)
	}
	if gotName != "selected profiles.json" {
		t.Errorf("suggested filename = %q, want clean base name", gotName)
	}
	if gotTitle == "" || gotFilterName == "" || gotPattern != "*.json" {
		t.Errorf("dialog options = %q %q %q", gotTitle, gotFilterName, gotPattern)
	}
}

func TestSaveTextFileCancelWritesNothing(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "cancelled.json")
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		return "", errors.New("cancelled by user")
	})
	path, err := (&App{}).SaveTextFile("x.json", "data")
	if err != nil {
		t.Fatalf("cancel returned error: %v", err)
	}
	if path != "" {
		t.Fatalf("cancel path = %q, want empty", path)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("cancel created file: %v", err)
	}
}

func TestSaveTextFileEmptyPathIsCancel(t *testing.T) {
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		return "   ", nil
	})
	path, err := (&App{}).SaveTextFile("x.json", "data")
	if err != nil || path != "" {
		t.Fatalf("empty dialog path = %q, %v; want empty nil", path, err)
	}
}

func TestSaveTextFilePropagatesDialogAndWriteErrors(t *testing.T) {
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		return "", errors.New("dialog failed")
	})
	if _, err := (&App{}).SaveTextFile("x.json", "data"); err == nil || !strings.Contains(err.Error(), "dialog failed") {
		t.Fatalf("dialog error = %v", err)
	}

	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		return filepath.Join(t.TempDir(), "missing", "out.json"), nil
	})
	if _, err := (&App{}).SaveTextFile("x.json", "data"); err == nil {
		t.Fatal("write into missing folder succeeded")
	}
}

func TestSaveAllDataAsWritesBackupWithoutMutatingStore(t *testing.T) {
	app := phaseFTestApp(t)
	dest := filepath.Join(t.TempDir(), "backup.json")
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		if filename == "" || !strings.HasSuffix(filename, ".json") {
			t.Errorf("backup filename = %q", filename)
		}
		return dest, nil
	})
	beforeSettings, beforeProfiles := snapshotState(t, app)
	path, err := app.SaveAllDataAs("")
	if err != nil {
		t.Fatalf("SaveAllDataAs = %v", err)
	}
	if path != dest {
		t.Fatalf("path = %q, want %q", path, dest)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	var f backupFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("saved backup is not valid JSON: %v", err)
	}
	if f.Version != backupVersion {
		t.Fatalf("backup version = %d, want %d", f.Version, backupVersion)
	}
	afterSettings, afterProfiles := snapshotState(t, app)
	if len(beforeProfiles) != len(afterProfiles) {
		t.Fatalf("save changed profiles: %d -> %d", len(beforeProfiles), len(afterProfiles))
	}
	if beforeSettings.Theme != afterSettings.Theme {
		t.Fatal("save changed settings")
	}

	// Cancelling does not write or fail.
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		return "", errors.New("cancelled by user")
	})
	path, err = app.SaveAllDataAs("backup.json")
	if err != nil || path != "" {
		t.Fatalf("cancelled SaveAllDataAs = %q, %v", path, err)
	}
}

func TestSaveAetherIdentityAsWritesEncryptedPackage(t *testing.T) {
	dir := t.TempDir()
	oldHook := aetherWorkDirHook
	aetherWorkDirHook = func() string { return dir }
	t.Cleanup(func() { aetherWorkDirHook = oldHook })

	content := "device_id = \"abc\"\nipv4 = \"172.16.0.2\"\n"
	if err := os.WriteFile(filepath.Join(dir, aetherKeyWgFile), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "identity.nekogo-aether")
	called := false
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		called = true
		if !strings.HasSuffix(filename, ".nekogo-aether") {
			t.Errorf("identity filename = %q", filename)
		}
		return dest, nil
	})
	app := &App{store: &ConfigStore{}}
	path, err := app.SaveAetherIdentityAs("correct horse battery", "")
	if err != nil {
		t.Fatalf("SaveAetherIdentityAs = %v", err)
	}
	if !called || path != dest {
		t.Fatalf("called=%v path=%q, want true %q", called, path, dest)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), base64.StdEncoding.EncodeToString([]byte(content))) {
		t.Fatal("saved identity package contains plaintext")
	}
	if _, err := base64.StdEncoding.DecodeString(string(raw)); err != nil {
		t.Fatalf("saved package is not base64: %v", err)
	}

	// A rejected passphrase fails before opening any dialog.
	withSavePrompt(t, func(a *App, title, filename, filterName, filterPattern string) (string, error) {
		t.Fatal("dialog opened for invalid passphrase")
		return "", nil
	})
	if _, err := app.SaveAetherIdentityAs("short", ""); err == nil {
		t.Fatal("short passphrase accepted")
	}
}
