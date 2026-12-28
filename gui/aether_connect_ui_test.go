package main

// Regression tests for the Aether connect summary's colored log line:
// the backend keeps the message plain text, and both the Console log
// viewer and the Aether log card render its fields through the shared
// LogMessage component so the real endpoint and effective settings stand
// out visibly.

import (
	"strings"
	"testing"
)

func TestAetherConnectLogLineIsColoredInConsoleAndAetherLog(t *testing.T) {
	fmtSrc := readFrontendSrc(t, "logFormat.ts")
	for _, want := range []string{
		`const CONNECT_PREFIX = 'Aether connect:'`,
		`token === '->'`,
		`'lcon-label'`,
		`'lcon-bind'`,
		`'lcon-endpoint'`,
		`'lcon-proto'`,
		`sni: 'lcon-sni'`,
		`scan: 'lcon-scan'`,
		`obf: 'lcon-obf'`,
		`ip: 'lcon-ip'`,
	} {
		if !strings.Contains(fmtSrc, want) {
			t.Errorf("logFormat.ts lacks %q", want)
		}
	}

	msg := readFrontendSrc(t, "components/LogMessage.vue")
	for _, want := range []string{
		`from '../logFormat'`,
		`parseLogSegments(props.message)`,
		`v-if="segments"`,
		`:class="seg.cls"`,
		`{{ seg.text }}`,
		`<template v-else>{{ message }}</template>`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("LogMessage.vue lacks %q", want)
		}
	}

	for _, rel := range []string{
		"components/LogViewer.vue",
		"components/AetherPanel.vue",
		"components/SNIPanel.vue",
	} {
		src := readFrontendSrc(t, rel)
		if !strings.Contains(src, `import LogMessage from './LogMessage.vue'`) {
			t.Errorf("%s does not import LogMessage", rel)
		}
		if !strings.Contains(src, `<LogMessage :message="l.message" />`) {
			t.Errorf("%s does not render log lines through LogMessage", rel)
		}
	}
	viewer := readFrontendSrc(t, "components/LogViewer.vue")
	if strings.Contains(viewer, `<span class="lv-msg">{{ l.message }}</span>`) {
		t.Error("LogViewer.vue still renders the connect line as plain uncolored text")
	}
	panel := readFrontendSrc(t, "components/AetherPanel.vue")
	if strings.Contains(panel, `<span class="sni-log-msg">{{ l.message }}</span>`) {
		t.Error("AetherPanel.vue still renders the connect line as plain uncolored text")
	}

	theme := readGuiFile(t, "frontend/src/styles/theme.css")
	for _, class := range []string{
		".lcon-label", ".lcon-bind", ".lcon-arrow", ".lcon-endpoint", ".lcon-proto",
		".lcon-key", ".lcon-eq", ".lcon-sni", ".lcon-scan", ".lcon-obf", ".lcon-ip",
	} {
		i := strings.Index(theme, class)
		if i < 0 {
			t.Errorf("theme.css lacks %s style for the connect log line", class)
			continue
		}
		rule := theme[i:]
		end := strings.Index(rule, "}")
		if end < 0 || !strings.Contains(rule[:end], "color:") {
			t.Errorf("theme.css rule %s has no color", class)
		}
	}
	if !strings.Contains(theme, ".lcon { direction: ltr; unicode-bidi: isolate; }") {
		t.Error("theme.css keeps the connect line LTR inside RTL locales")
	}

	tokens := readGuiFile(t, "frontend/src/styles/v2rayn-like.css")
	for _, token := range []string{
		"--log-connect-label:", "--log-connect-bind:", "--log-connect-arrow:",
		"--log-connect-endpoint:", "--log-connect-proto:", "--log-connect-key:",
		"--log-connect-sni:", "--log-connect-scan:", "--log-connect-obf:", "--log-connect-ip:",
	} {
		if strings.Count(tokens, token) < 2 {
			t.Errorf("v2rayn-like.css defines %s for both themes (%d occurrences)", token, strings.Count(tokens, token))
		}
	}
}

// TestSNISpoofConnectLogLineIsColoredInConsoleAndSNILog covers the SNI
// spoofing connect summary: the plain backend text
// "SNI spoofing connected with sni: <sni> ip: <ip>" is split into
// colored lcon fields by the same shared LogMessage component used by the
// Console log viewer and the SNI tab log card.
func TestSNISpoofConnectLogLineIsColoredInConsoleAndSNILog(t *testing.T) {
	fmtSrc := readFrontendSrc(t, "logFormat.ts")
	for _, want := range []string{
		`const SNI_CONNECT_PREFIX = 'SNI spoofing connected with'`,
		`key === 'sni:' || key === 'ip:'`,
		`valueClass = key === 'sni:' ? 'lcon-sni' : 'lcon-ip'`,
		`message.startsWith(SNI_CONNECT_PREFIX)`,
		`cls: 'lcon-label'`,
		`cls: 'lcon-key'`,
	} {
		if !strings.Contains(fmtSrc, want) {
			t.Errorf("logFormat.ts lacks SNI spoof connect handling %q", want)
		}
	}
	// The SNI tab log card and Console log viewer both render every line
	// through LogMessage; the backend emits the info line on source "spoof".
	panel := readFrontendSrc(t, "components/SNIPanel.vue")
	if !strings.Contains(panel, `<LogMessage :message="l.message" />`) {
		t.Error("SNIPanel.vue does not render spoof logs through LogMessage")
	}
	viewer := readFrontendSrc(t, "components/LogViewer.vue")
	if !strings.Contains(viewer, `<LogMessage :message="l.message" />`) {
		t.Error("LogViewer.vue does not render logs through LogMessage")
	}
	backend := readLocalSrc(t, "app.go")
	if !strings.Contains(backend, `SNI spoofing connected with sni: %s ip: %s`) {
		t.Error("app.go does not emit the SNI spoofing connected info line")
	}
	if !strings.Contains(backend, `a.emitLogPinned("spoof", "info", fmt.Sprintf("SNI spoofing connected with sni: %s ip: %s", sni, ip))`) {
		t.Error("SNI spoofing connected line is not logged (pinned) at info level on the spoof source")
	}
}
