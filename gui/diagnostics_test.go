package main

import (
	"archive/zip"
	"io"
	"os"
	"strings"
	"testing"
)

func TestRedactTextScrubsCredentials(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	raw := `dial vless://11111111-2222-3333-4444-555555555555@example.org:443 ` +
		`token=supersecret password=hunter2 ` + home + `\AppData\Roaming\NekoGo\config.json` + "\n" +
		`{"password":"jsonsecret","auth":"bearer abcdef0123"}` + "\n" +
		"private_key: yamlsecret\n"
	got := redactText(raw)
	for _, secret := range []string{
		"11111111-2222-3333-4444-555555555555",
		"supersecret",
		"hunter2",
		"jsonsecret",
		"abcdef0123",
		"yamlsecret",
		home,
	} {
		if strings.Contains(got, secret) {
			t.Errorf("redactText left %q in %q", secret, got)
		}
	}
	for _, want := range []string{"<uuid>", "<redacted>", "%USERPROFILE%"} {
		if !strings.Contains(got, want) {
			t.Errorf("redactText = %q, want %q", got, want)
		}
	}
}

func TestExportDiagnosticsWritesRedactedBundle(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secretUUID := "11111111-2222-3333-4444-555555555555"
	if _, err := store.SaveProfiles([]Profile{{
		ID:           "p1",
		Name:         "Tokyo",
		Protocol:     "vless",
		Address:      "example.org",
		Port:         443,
		IDOrPassword: secretUUID,
		TLS:          true,
		Network:      "ws",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddSubscription(Subscription{
		URL:  "https://provider.example/sub?token=supersecret",
		Name: "feed",
	}); err != nil {
		t.Fatal(err)
	}

	app := &App{store: store}
	app.emitLog("gui", "warn", "profile "+secretUUID+" failed with password=hunter2")

	result, err := app.ExportDiagnostics()
	if err != nil {
		t.Fatal(err)
	}
	if result.Files != 3 {
		t.Errorf("Files = %d, want summary/json/logs", result.Files)
	}
	if result.Logs != 1 {
		t.Errorf("Logs = %d, want the one buffered line", result.Logs)
	}
	if result.Bytes <= 0 {
		t.Error("empty bundle")
	}
	if _, err := os.Stat(result.Path); err != nil {
		t.Fatalf("bundle not on disk: %v", err)
	}

	zr, err := zip.OpenReader(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(data)
	}
	for _, name := range []string{"summary.txt", "diagnostics.json", "logs.txt"} {
		if _, ok := files[name]; !ok {
			t.Errorf("bundle missing %s", name)
			continue
		}
		body := files[name]
		for _, secret := range []string{secretUUID, "supersecret", "hunter2"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaked %q", name, secret)
			}
		}
	}
	if !strings.Contains(files["diagnostics.json"], `"profiles"`) {
		t.Error("diagnostics.json lost the profile facts")
	}
	if !strings.Contains(files["summary.txt"], "WebView2:") {
		t.Error("summary lost the WebView2 line")
	}
	if !strings.Contains(files["summary.txt"], "provider.example") {
		t.Errorf("summary lost the feed host:\n%s", files["summary.txt"])
	}
}
