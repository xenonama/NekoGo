package main

// Contracts for Settings -> Tools and the shared Cloudflare TLS scanner:
// the Tools tab must exist in both modes (no advanced-only gate), Console
// must be a pure log viewer, the old WireGuard keygen card and the
// WireGuard config generator must be gone, and the SNI / profile editors
// must all use the same shared scanner instead of separate probes.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestToolsTabExistsInBothModesAndMovesToolsOutOfConsole(t *testing.T) {
	settings := readFrontendSrc(t, filepath.Join("components", "SettingsPanel.vue"))
	for _, want := range []string{
		"key: 'tools', label: 'Tools'",
		"tab === 'tools'",
		"<ToolsPanel @navigate=\"(v) => emit('navigate', v)\" />",
		"import ToolsPanel from './ToolsPanel.vue'",
		`emit('navigate'`,
		"view: 'proxies'",
	} {
		if !strings.Contains(settings, want) {
			t.Errorf("SettingsPanel.vue lacks Tools tab wiring %q", want)
		}
	}
	// No other tab may be hidden in Simple mode: Tools is shared.
	if regexp.MustCompile(`key:\s*'tools'[^}]*show:`).MatchString(settings) {
		t.Error("Tools tab has a visibility gate; it must render in both Simple and Advanced modes")
	}
	// Tools renders before Updates (or at least exists in the tab list);
	// order itself is cosmetic, but it must not be added after a trailing
	// tab in a way that breaks the tab bar.
	if strings.Index(settings, "key: 'tools'") > strings.Index(settings, "key: 'updates'") {
		t.Error("Tools tab is listed after Updates")
	}

	tools := readFrontendSrc(t, filepath.Join("components", "ToolsPanel.vue"))
	for _, want := range []string{
		"<CloudflareScanner",
		"<NetworkTools",
		"<SystemTools",
	} {
		if !strings.Contains(tools, want) {
			t.Errorf("ToolsPanel.vue lacks %q", want)
		}
	}
	for _, gone := range []string{"WireGuardGenerator", "WireGuard Config Generator"} {
		if strings.Contains(tools, gone) {
			t.Errorf("ToolsPanel.vue still renders the removed WireGuard generator (%q)", gone)
		}
	}

	shell := readFrontendSrc(t, filepath.Join("components", "SimpleShell.vue"))
	for _, want := range []string{
		`<SettingsPanel @navigate="onNav" />`,
		`<ConsolePanel :only="['logs']" start-tab="logs" hide-tabs />`,
		"Application logs.",
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("SimpleShell.vue lacks %q", want)
		}
	}
	for _, gone := range []string{"NetworkTools.vue", "SystemTools.vue"} {
		if strings.Contains(shell, gone) {
			t.Errorf("SimpleShell.vue still imports/renders %s directly in Console", gone)
		}
	}

	// ConsolePanel stays embed-compatible even though the Console page is
	// logs-only.
	console := readFrontendSrc(t, filepath.Join("components", "ConsolePanel.vue"))
	for _, want := range []string{
		"only?: ConsoleTab[]",
		"startTab?: ConsoleTab",
		"hideTabs?: boolean",
		"function defaultTab()",
	} {
		if !strings.Contains(console, want) {
			t.Errorf("ConsolePanel.vue lost prop/fallback contract %q", want)
		}
	}

	systools := readFrontendSrc(t, filepath.Join("components", "adv", "SystemTools.vue"))
	for _, gone := range []string{"WireGuard Key Pair", "genWgKeyPair", "generate-keypair", "wg-keygen"} {
		if strings.Contains(systools, gone) {
			t.Errorf("SystemTools.vue still carries the old WireGuard keygen (%q)", gone)
		}
	}
}

func TestWireGuardConfigGeneratorRemoved(t *testing.T) {
	// The WireGuard config generator (component, WARP registration backend
	// and its keypair/preview helpers) was removed entirely.
	for _, file := range []string{
		filepath.Join("frontend", "src", "components", "WireGuardGenerator.vue"),
		"warp_register.go",
		"warp_register_test.go",
	} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("%s must be deleted (stat err: %v)", file, err)
		}
	}
	for _, file := range []string{"app.go", "wireguard.go", "systools.go", "types.go"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		for _, gone := range []string{"RegisterWarp", "GenWgKeyPair", "DeriveWgPublicKey", "WarpRegistration", "WgKeyPair"} {
			if strings.Contains(string(raw), gone) {
				t.Errorf("%s still references removed generator symbol %q", file, gone)
			}
		}
	}

	tools := readFrontendSrc(t, filepath.Join("components", "ToolsPanel.vue"))
	if strings.Contains(tools, "WireGuardGenerator") {
		t.Error("ToolsPanel.vue still imports/renders the WireGuard config generator")
	}
	settings := readFrontendSrc(t, filepath.Join("components", "SettingsPanel.vue"))
	if strings.Contains(settings, "WireGuard config generator") {
		t.Error("SettingsPanel.vue still advertises the WireGuard config generator")
	}
	if !strings.Contains(settings, "Cloudflare TLS scanner, network and system tools") {
		t.Error("SettingsPanel.vue does not carry the updated Tools subtitle")
	}

	api := readFrontendSrc(t, "api.ts")
	for _, want := range []string{
		"scanCloudflare",
		"cancelCloudflareScan",
		"cloudflareScanStatus",
		"getCloudflareScanResults",
		"clearCloudflareScanResults",
		"applyCloudflareScanResult",
		"cloudflareScanExportJSON",
		"cloudflareScanExportIPPort",
		"previewProfileConfig",
	} {
		if !strings.Contains(api, want) {
			t.Errorf("api.ts lacks shared scanner wrapper %q", want)
		}
	}
	for _, gone := range []string{
		"registerWarp", "App.RegisterWarp", "genWgKeyPair", "App.GenWgKeyPair",
		"deriveWgPublicKey", "App.DeriveWgPublicKey", "WarpRegistration", "WgKeyPair",
	} {
		if strings.Contains(api, gone) {
			t.Errorf("api.ts still exposes removed generator API %q", gone)
		}
	}
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	for _, want := range []string{
		"wireGuardPrivateKey",
		"wireGuardPeerPublicKey",
		"wireGuardAddress",
		"wireGuardMtu",
		"wireGuardReserved",
		"wireGuardKeepalive",
		"cloudflareScanResults",
		"CloudflareScanResult",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("types/index.ts lacks %q", want)
		}
	}
	for _, gone := range []string{"WarpRegistration", "WgKeyPair", "peerPublicKey", "endpointHost"} {
		if strings.Contains(types, gone) {
			t.Errorf("types/index.ts still carries removed generator type %q", gone)
		}
	}

	bindings, err := os.ReadFile(filepath.Join("frontend", "bindings", "nekogo", "app.ts"))
	if err != nil {
		t.Fatalf("reading generated bindings: %v", err)
	}
	for _, gone := range []string{"RegisterWarp", "GenWgKeyPair", "DeriveWgPublicKey"} {
		if strings.Contains(string(bindings), gone) {
			t.Errorf("generated bindings still expose removed method %q", gone)
		}
	}
	models, err := os.ReadFile(filepath.Join("frontend", "bindings", "nekogo", "models.ts"))
	if err != nil {
		t.Fatalf("reading generated models: %v", err)
	}
	for _, gone := range []string{"WarpRegistration", "WgKeyPair"} {
		if strings.Contains(string(models), gone) {
			t.Errorf("generated models still expose removed type %q", gone)
		}
	}
}

func TestCloudflareScannerIsSharedBySNIAndProfileForms(t *testing.T) {
	scanner := readFrontendSrc(t, filepath.Join("components", "CloudflareScanner.vue"))
	for _, want := range []string{
		"useCloudflareScanStore",
		"www.cloudflare.com",
		"443, 2053, 2083, 2087, 2096, 8443",
		"store.scan(req)",
		"store.applyToSNI(",
		"store.exportJSON()",
		"store.exportIPPort()",
		"Download JSON",
		"Download IP:port",
		"store.cancel()",
		"emit('pick', r)",
	} {
		if !strings.Contains(scanner, want) {
			t.Errorf("CloudflareScanner.vue lacks %q", want)
		}
	}
	store := readFrontendSrc(t, filepath.Join("stores", "cloudflareScan.ts"))
	for _, want := range []string{
		"defineStore('cloudflareScan'",
		"backend.getCloudflareScanResults()",
		"backend.scanCloudflare(req)",
		"backend.applyCloudflareScanResult(req)",
		"settings.settings = updated",
		"syncSettingsResults()",
	} {
		if !strings.Contains(store, want) {
			t.Errorf("stores/cloudflareScan.ts lacks %q", want)
		}
	}
	picker := readFrontendSrc(t, filepath.Join("components", "CloudflarePicker.vue"))
	for _, want := range []string{"<CloudflareScanner pickable", "@pick=\"onPick\"", "emit('close')"} {
		if !strings.Contains(picker, want) {
			t.Errorf("CloudflarePicker.vue lacks %q", want)
		}
	}
	sni := readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue"))
	for _, want := range []string{
		"useCloudflareScanStore()",
		"void cfStore.load()",
		"<CloudflarePicker",
		"cfStore.applyToSNI(",
		"Find Cloudflare IPs",
	} {
		if !strings.Contains(sni, want) {
			t.Errorf("SNIPanel.vue lacks shared scanner wiring %q", want)
		}
	}
	form := readFrontendSrc(t, filepath.Join("components", "ProfileForm.vue"))
	for _, want := range []string{
		"<CloudflarePicker",
		"v-model=\"model.wireGuardPrivateKey\"",
		"v-model=\"model.wireGuardPeerPublicKey\"",
		"v-model=\"model.wireGuardAddress\"",
		"v-model.number=\"model.wireGuardMtu\"",
		"v-model=\"model.wireGuardReserved\"",
		"v-model.number=\"model.wireGuardKeepalive\"",
		"function onWgPick(",
		"readText",
		"pasteWgKey('private')",
		"pasteWgKey('peer')",
		"Paste private key",
		"Paste server public key",
	} {
		if !strings.Contains(form, want) {
			t.Errorf("ProfileForm.vue lacks WireGuard field/picker wiring %q", want)
		}
	}
	clip := readFrontendSrc(t, "clipboard.ts")
	for _, want := range []string{
		"export async function copyText",
		"export async function readText",
		"Clipboard.SetText(",
		"Clipboard.Text()",
		"navigator.clipboard.readText()",
		"execCommand('copy')",
	} {
		if !strings.Contains(clip, want) {
			t.Errorf("clipboard.ts lacks %q", want)
		}
	}

	fa := readFrontendLocale(t, "fa.ts")
	for _, key := range []string{
		`"Tools":`,
		`"Cloudflare TLS scanner, network and system tools":`,
		`"Cloudflare TLS Scanner":`,
		`"WireGuard Private Key":`,
		`"Application logs.":`,
		`"Hysteria 2 and TUIC need a Raw outbound JSON entry below; the form fields above do not configure them.":`,
		`"Download JSON":`,
		`"Download IP:port":`,
		`"Paste private key":`,
		`"Paste server public key":`,
		`"Paste failed: clipboard is empty or unavailable.":`,
	} {
		if !strings.Contains(fa, key) {
			t.Errorf("fa.ts lacks Tools translation key %q", key)
		}
	}
	for _, old := range []string{
		`"WireGuard Key Generator":`,
		`"WireGuard key generator, Cloudflare TLS scanner, network and system tools":`,
		`"Server Public Key (WARP key filled automatically)":`,
		`"WARP's server public key is used automatically. Replace it only for a custom WireGuard server.":`,
		`"WireGuard Config Generator":`,
		`"WireGuard config generator, Cloudflare TLS scanner, network and system tools":`,
		`"Server Public Key (automatic from Cloudflare WARP)":`,
		`"Filled automatically from Cloudflare WARP registration for the generated key. Replace it only for a custom WireGuard server.":`,
		`"Use proxy for Cloudflare WARP registration":`,
	} {
		if strings.Contains(fa, old) {
			t.Errorf("fa.ts still carries an obsolete generator/WARP string %s", old)
		}
	}
	for _, dynamic := range []string{
		`[/^(\d+)\/(\d+) probed · (\d+) OK · (\d+) failed$/`,
		`[/^Showing the (\d+) fastest of (\d+) endpoints\.$/`,
		`[/^Found (\d+) working endpoints?\.$/`,
		`[/^Added "(.+)" to Proxies\.$/`,
		`[/^Applied (.+) \((.+)\) to SNI Spoofing\.$/`,
		`[/^(\d+) cached result\(s\), fastest first\.$/`,
	} {
		if !strings.Contains(fa, dynamic) {
			t.Errorf("fa.ts lacks dynamic translation %q", dynamic)
		}
	}
}
