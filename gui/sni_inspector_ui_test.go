package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestSniListCardHasTLSInspector guards the per-row TLS inspector (feature
// 11): every row exposes an info toggle and, when expanded, shows the TLS
// version, handshake time, ALPN, certificate issuer/subject and — for a
// failed row — a human-readable failure class.
func TestSniListCardHasTLSInspector(t *testing.T) {
	card := withoutComments(readFrontendSrc(t, filepath.Join("components", "SniListCard.vue")))
	for _, want := range []string{
		`@click="toggleInspect(r.key)"`,
		`v-if="expandedKey === r.key"`,
		`expandedKey.value === key ? '' : key`,
		`r.tls`,
		`r.ms`,
		`r.alpn`,
		`r.issuer`,
		`r.subject`,
		`r.errorKind`,
		`errorKindLabel(r.errorKind)`,
		`case 'timeout'`,
		`case 'reset'`,
		`case 'record-header'`,
		`case 'cert'`,
		`case 'alert'`,
		`case 'refused'`,
		`case 'dns'`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("SniListCard.vue is missing TLS inspector piece %q", want)
		}
	}
}

// TestSNIPanelMapsInspectorFields keeps the row mapping wired to the
// backend's persisted stamp fields; a renamed wire field would silently
// blank the inspector.
func TestSNIPanelMapsInspectorFields(t *testing.T) {
	panel := withoutComments(readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue")))
	for _, want := range []string{
		"lastIssuer",
		"lastSubject",
		"lastAlpn",
		"lastErrorKind",
		"tls: e.lastTls",
		"issuer: e.lastIssuer",
		"subject: e.lastSubject",
		"alpn: e.lastAlpn",
		"errorKind: e.lastErrorKind",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("SNIPanel.vue row mapping is missing %q", want)
		}
	}
}

// TestSNIPanelHasNoRoutingDryRun: the Routing dry-run card was removed
// from the SNI tab; the panel must no longer render or wire it (the
// backend preview binding stays exposed for other callers).
func TestSNIPanelHasNoRoutingDryRun(t *testing.T) {
	panel := withoutComments(readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue")))
	for _, gone := range []string{
		"Routing dry-run",
		"preview.route",
		"preview.endpointIp",
		"preview.endpointPort",
		"preview.fakeSni",
		"preview.configPath",
		"preview.argv.join(' ')",
		"preview.configJson",
		"preview.warnings",
		"backend.spoofPreview(",
		`@click="previewSpoof"`,
		`copyPreview('argv')`,
		`copyPreview('config')`,
		"previewProfileId",
		"previewOptions",
	} {
		if strings.Contains(panel, gone) {
			t.Errorf("SNIPanel.vue still carries the removed dry-run card piece %q", gone)
		}
	}
	if strings.Contains(panel, "\uFFFD") {
		t.Error("SNIPanel.vue contains U+FFFD replacement characters (encoding corruption)")
	}
}

// TestSNIPanelGeneratorDelegatesToBackend: generation happens in the Go
// App method (GenerateSpoofProfile); the panel must call it and must not
// bake a pinned IP or local-chain port rewrite into the copy itself.
func TestSNIPanelGeneratorDelegatesToBackend(t *testing.T) {
	panel := withoutComments(readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue")))
	for _, want := range []string{
		"backend.generateSpoofProfile(generatorProfileId.value, generatorName.value)",
		"127.0.0.1",
		"chosen at connect time",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("SNIPanel.vue generator is missing %q", want)
		}
	}
	for _, gone := range []string{
		"address: spoofIP",
		"localChain ? { port: 443 }",
		"isLocalChainAddress",
		"Select or check an IP in the SNI list first.",
		"Select a normal profile first.",
	} {
		if strings.Contains(panel, gone) {
			t.Errorf("SNIPanel.vue still carries old generator piece %q", gone)
		}
	}
	fa := readFrontendSrc(t, filepath.Join("locales", "fa.ts"))
	for _, want := range []string{
		"Duplicate a normal profile as an SNI Spoofing config. The generated profile points to 127.0.0.1, and the IP and decoy SNI are chosen at connect time. The original profile stays unchanged.",
		"127.0.0.1",
	} {
		if !strings.Contains(fa, want) {
			t.Errorf("Farsi locale missing generator translation marker %q", want)
		}
	}
	if strings.Contains(fa, "Select or check an IP in the SNI list first.") {
		t.Error("Farsi locale still carries the removed select-IP generator message")
	}
}

func TestSpoofPreviewBindingExposed(t *testing.T) {
	api := readFrontendSrc(t, filepath.Join("api.ts"))
	if !strings.Contains(api, "spoofPreview") {
		t.Error("api.ts does not wrap backend.spoofPreview")
	}
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	for _, want := range []string{"interface SpoofPreviewResult", "endpointIp", "endpointPort", "fakeSni", "configPath", "argv", "configJson", "warnings"} {
		if !strings.Contains(types, want) {
			t.Errorf("types/index.ts SpoofPreviewResult is missing %q", want)
		}
	}
}
