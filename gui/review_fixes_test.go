package main

// Contracts for the review follow-up UX fixes: raw-only protocol guidance
// in the profile form, Tor bootstrap progress in the connection card, and
// the credential-exposure notice in the docs. The backend halves live in
// tor_daemon_test.go and config_test.go.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFrontendLocale(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("frontend", "src", "locales", rel))
	if err != nil {
		t.Fatalf("reading locale %s: %v", rel, err)
	}
	return string(raw)
}

func readRepoDoc(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(raw)
}

func TestRawOnlyProtocolFormHintAndFarsi(t *testing.T) {
	form := readFrontendSrc(t, filepath.Join("components", "ProfileForm.vue"))
	hint := "WireGuard, Hysteria 2 and TUIC need a Raw outbound JSON entry below; the form fields above do not configure them."
	for _, want := range []string{
		"const rawOnlyProtocols = ['wireguard', 'hysteria2', 'tuic']",
		"const rawOnlyProtocol = computed(() => rawOnlyProtocols.includes(model.protocol) && !model.rawOutbound?.trim())",
		`<p v-if="rawOnlyProtocol" class="muted">` + hint + `</p>`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("ProfileForm.vue lacks raw-only protocol hint wiring %q", want)
		}
	}
	fa := readFrontendLocale(t, "fa.ts")
	if !strings.Contains(fa, hint) {
		t.Errorf("fa.ts lacks the exact raw-only protocol hint key")
	}
	if !strings.Contains(fa, `"Starting Tor bootstrap…"`) {
		t.Errorf("fa.ts lacks the exact Tor bootstrap start key")
	}
	for _, pattern := range []string{
		`[/^Tor bootstrap: (\d+)%$/`,
		`[/^first fetch can take up to (\d+) minutes$/`,
	} {
		if !strings.Contains(fa, pattern) {
			t.Errorf("fa.ts lacks dynamic Tor bootstrap translation %q", pattern)
		}
	}
}

func TestTorBootstrapConnectionCardWiring(t *testing.T) {
	card := readFrontendSrc(t, filepath.Join("components", "ConnectionCard.vue"))
	for _, want := range []string{
		"connection.status.torBootPct",
		"connection.status.torBootBudgetSec",
		"const torBootVisible = computed(",
		"connecting.value && torBootBudgetSec.value > 0 && torBootPct.value < 100",
		"Tor bootstrap: ${torBootPct.value}%",
		"first fetch can take up to {{ torBootBudgetMin }} minutes",
		"torBootBudgetSec.value >= 600",
		`class="nb-conn-tor"`,
		`:style="{ width: torBootPct + '%' }"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("ConnectionCard.vue lacks Tor bootstrap wiring %q", want)
		}
	}
	api := readFrontendSrc(t, "api.ts")
	for _, want := range []string{
		"torBootPct: Number(m?.['torBootPct'] ?? 0)",
		"torBootBudgetSec: Number(m?.['torBootBudgetSec'] ?? 0)",
	} {
		if !strings.Contains(api, want) {
			t.Errorf("api.ts does not map %q", want)
		}
	}
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	for _, want := range []string{"torBootPct?: number", "torBootBudgetSec?: number"} {
		if !strings.Contains(types, want) {
			t.Errorf("ConnStatus type lacks %q", want)
		}
	}
	theme := readFrontendSrc(t, filepath.Join("styles", "theme.css"))
	for _, want := range []string{".nb-conn-tor {", ".nb-conn-tor-fill {"} {
		if !strings.Contains(theme, want) {
			t.Errorf("theme.css lacks Tor bootstrap style %q", want)
		}
	}
}

func TestCredentialExposureNoticeInDocs(t *testing.T) {
	readme := readRepoDoc(t, "README.md")
	fa := readRepoDoc(t, "README_FA.md")
	security := readRepoDoc(t, "SECURITY.md")
	top := readme
	if i := strings.Index(top, "## Tech stack"); i > 0 {
		top = top[:i]
	}
	for _, want := range []string{"212aa6bc", "4dbecb4b", "rotate", "SECURITY.md"} {
		if !strings.Contains(top, want) {
			t.Errorf("README top warning lacks %q", want)
		}
	}
	faTop := fa
	if i := strings.Index(faTop, "## پشته‌ی فناوری"); i > 0 {
		faTop = faTop[:i]
	}
	for _, want := range []string{"212aa6bc", "4dbecb4b", "rotate", "SECURITY.md"} {
		if !strings.Contains(faTop, want) {
			t.Errorf("README_FA top warning lacks %q", want)
		}
	}
	for _, want := range []string{
		"sni spoofing/spoof_config.txt",
		"212aa6bc",
		"4dbecb4b",
		"rotate",
	} {
		if !strings.Contains(strings.ToLower(security), strings.ToLower(want)) {
			t.Errorf("SECURITY.md lacks %q", want)
		}
	}
}
