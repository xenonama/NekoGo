package main

// Contracts for Settings -> Tools and the shared Cloudflare TLS scanner:
// the Tools tab must exist in both modes (no advanced-only gate), Console
// must be a pure log viewer, the old WireGuard keygen card must be gone
// from SystemTools, and the WireGuard / SNI / profile editors must all use
// the same shared scanner instead of separate key generators or probes.

import (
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
		"<WireGuardGenerator",
		"<CloudflareScanner",
		"<NetworkTools",
		"<SystemTools",
		"@navigate",
	} {
		if !strings.Contains(tools, want) {
			t.Errorf("ToolsPanel.vue lacks %q", want)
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

func TestWireGuardGeneratorUsesSharedScannerAndSavesProxies(t *testing.T) {
	gen := readFrontendSrc(t, filepath.Join("components", "WireGuardGenerator.vue"))
	for _, want := range []string{
		"<CloudflarePicker",
		"initial-sni=\"www.cloudflare.com\"",
		"backend.genWgKeyPair()",
		"backend.deriveWgPublicKey(",
		"wireGuardPrivateKey",
		"wireGuardPeerPublicKey",
		"wireGuardAddress",
		"wireGuardMtu",
		"wireGuardReserved",
		"wireGuardKeepalive",
		"172.16.0.2/32",
		"1420",
		"25",
		"backend.previewProfileConfig(p, '')",
		"profiles.save(p)",
		"protocol: 'wireguard'",
		"emit('navigate', 'proxies')",
		"Open Proxies",
	} {
		if !strings.Contains(gen, want) {
			t.Errorf("WireGuardGenerator.vue lacks %q", want)
		}
	}
	// The generator must not hand-author a raw outbound JSON box: it saves
	// a native typed profile so Preview and Proxies use the core builders.
	if strings.Contains(gen, "rawOutbound") {
		t.Error("WireGuardGenerator.vue builds rawOutbound instead of native typed fields")
	}
	api := readFrontendSrc(t, "api.ts")
	for _, want := range []string{
		"deriveWgPublicKey",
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
			t.Errorf("api.ts lacks shared scanner/WG wrapper %q", want)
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
	} {
		if !strings.Contains(form, want) {
			t.Errorf("ProfileForm.vue lacks WireGuard field/picker wiring %q", want)
		}
	}

	fa := readFrontendLocale(t, "fa.ts")
	for _, key := range []string{
		`"Tools":`,
		`"WireGuard Key Generator":`,
		`"Cloudflare TLS Scanner":`,
		`"WireGuard Private Key":`,
		`"Preview Config":`,
		`"Add Config → Proxies":`,
		`"Application logs.":`,
		`"Hysteria 2 and TUIC need a Raw outbound JSON entry below; the form fields above do not configure them.":`,
		`"Download JSON":`,
		`"Download IP:port":`,
	} {
		if !strings.Contains(fa, key) {
			t.Errorf("fa.ts lacks Tools translation key %q", key)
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
