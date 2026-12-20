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

// TestSNIPanelHasRoutingDryRun guards feature 13's UI: the dry-run card
// previews the resolved endpoint, decoy, config path, engine argv and
// sanitized config without starting anything.
func TestSNIPanelHasRoutingDryRun(t *testing.T) {
	panel := withoutComments(readFrontendSrc(t, filepath.Join("components", "SNIPanel.vue")))
	for _, want := range []string{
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
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("SNIPanel.vue dry-run card is missing %q", want)
		}
	}
	if strings.Contains(panel, "\uFFFD") {
		t.Error("SNIPanel.vue contains U+FFFD replacement characters (encoding corruption)")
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
