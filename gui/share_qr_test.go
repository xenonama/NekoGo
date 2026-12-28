package main

// Regression tests for QR-code sharing: every share entry point must
// build the link through backend.buildShareLink and render a scannable
// QR code in front of that same link, with the copy action kept.

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestShareQRComponentEncodesLinkInFront(t *testing.T) {
	qr := readFrontendSrc(t, "components/ShareQR.vue")
	for _, want := range []string{
		`from 'qrcode-generator'`,
		`qrcode(0, 'M')`,
		`qr.addData(value, 'Byte')`,
		`qr.make()`,
		`qr.createSvgTag(`,
		`class="nb-qr-frame"`,
		`class="nb-qr-link"`,
		`copyText(props.link)`,
		`'Copy link'`,
		`@click.self="$emit('close')"`,
	} {
		if !strings.Contains(qr, want) {
			t.Errorf("ShareQR.vue lacks %q", want)
		}
	}
	qrAt := strings.Index(qr, `class="nb-qr-frame"`)
	linkAt := strings.Index(qr, `class="nb-qr-link"`)
	if qrAt < 0 || linkAt < 0 || qrAt > linkAt {
		t.Error("ShareQR.vue does not render the QR code before the share link")
	}
	if !strings.Contains(qr, `v-html="svg"`) {
		t.Error("ShareQR.vue does not display the generated QR SVG")
	}
	// The SVG tag is generated from the link's data, never from markup
	// the link could inject.
	if strings.Contains(qr, `v-html="link"`) {
		t.Error("ShareQR.vue injects the raw link as markup")
	}
	pkg := readGuiFile(t, filepath.Join("frontend", "package.json"))
	if !strings.Contains(pkg, `"qrcode-generator"`) {
		t.Error("frontend/package.json does not declare qrcode-generator")
	}
}

func TestProxiesShareQREntryPoints(t *testing.T) {
	src := readFrontendSrc(t, "components/ProxiesTable.vue")
	for _, want := range []string{
		`import ShareQR from './ShareQR.vue'`,
		`<ShareQR :show="shareQR.open" :link="shareQR.link" :name="shareQR.name" @close="closeShareQR" />`,
		`<Icon name="qr" :size="15" /><span>Share</span>`,
		`{ label: 'Share', icon: 'qr', run: () => openShareQR(p.id, p.name) }`,
		`backend.buildShareLink(id)`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("ProxiesTable.vue lacks %q", want)
		}
	}
	// One Share entry in the row overflow menu and one in the right-click
	// menu, both opening the QR dialog that also owns the Copy link action.
	// A separate "Copy share link" menu item would duplicate that action.
	if n := strings.Count(src, `openShareQR(`); n != 3 {
		t.Errorf("ProxiesTable.vue has %d openShareQR references, want definition + row menu + context menu", n)
	}
	if strings.Contains(src, `copyShareLink`) || strings.Contains(src, `Copy share link`) || strings.Contains(src, `Share QR code`) {
		t.Error(`ProxiesTable.vue still has a separate copy-share action or the old "Share QR code" label`)
	}
	body := fnBody(t, src, "openShareQR")
	if !strings.Contains(body, "backend.buildShareLink") {
		t.Errorf("openShareQR does not build the link through the backend:\n%s", body)
	}
	if !strings.Contains(body, "shareQR.link = link") {
		t.Errorf("openShareQR does not hand the built link to the QR modal:\n%s", body)
	}
	icon := readFrontendSrc(t, "components/Icon.vue")
	if !strings.Contains(icon, "| 'qr'") || !strings.Contains(icon, "qr:") {
		t.Error("Icon.vue has no qr icon for the share action")
	}
}

func TestShareQRLocaleAndImportHint(t *testing.T) {
	fa := readFrontendLocale(t, "fa.ts")
	for _, key := range []string{
		`"Share":`,
		`"Share config":`,
		`"Scan this QR code or copy the link to share this config.":`,
		`"Copy link":`,
		`"No share link available for this config.":`,
	} {
		if !strings.Contains(fa, key) {
			t.Errorf("fa.ts is missing QR share translation key %s", key)
		}
	}
	if strings.Contains(fa, `"Share QR code":`) || strings.Contains(fa, `"Copy share link":`) {
		t.Error("fa.ts still translates the removed Share QR code / Copy share link labels")
	}
	if strings.Contains(fa, "\uFFFD") {
		t.Error("fa.ts contains U+FFFD replacement characters")
	}
	modal := readFrontendSrc(t, "components/ImportModal.vue")
	if !strings.Contains(modal, "aether://") || !strings.Contains(modal, "wireguard://") {
		t.Error("ImportModal.vue hint does not mention aether:// and wireguard://")
	}
	if !strings.Contains(fa, "One link per line. Supports vmess://, vless://, trojan://, ss://, socks://, wireguard://, aether:// and http(s):// subscription URLs.") {
		t.Error("fa.ts lacks the updated import hint translation")
	}
	if strings.Contains(fa, "One link per line. Supports vmess://, vless://, trojan://, ss://, socks:// and") {
		t.Error("fa.ts still carries the stale import hint translation")
	}
}
