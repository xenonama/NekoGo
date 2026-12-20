package main

// The Settings tab is frontend-only, so its contract is pinned the way
// about_versions_test.go pins the Version stats card: read the source and
// assert what the user actually sees. Behaviour that a source check cannot
// reach — the port field's parsing, the dialog's answer — is driven in the
// browser through the same store the component reads.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func settingsSrc(t *testing.T) string {
	t.Helper()
	return readFrontendSrc(t, filepath.Join("components", "SettingsPanel.vue"))
}

// readLocalSrc reads a file next to the test binary's working directory —
// the engine source, for the checks that compare a panel list against the
// renderer's own.
func readLocalSrc(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(raw)
}

// TestSettingsHeroNamesThisApp: the tab's own hero card said "Customize
// your NekoBox experience". NekoBox is the core this GUI drives, not the
// product — the About tab says so in its first line — and the sentence
// sits above every setting the user is about to change.
func TestSettingsHeroNamesThisApp(t *testing.T) {
	src := settingsSrc(t)
	for _, want := range []string{"your NekoBox experience", "NekoBox experience"} {
		if strings.Contains(src, want) {
			t.Errorf("Settings hero still says %q", want)
		}
	}
	line := regexp.MustCompile(`<p>([^<]*)</p>`).FindStringSubmatch(src)
	if line == nil || !strings.Contains(line[1], "NekoGo") {
		t.Errorf("Settings hero subtitle names neither the app nor what the tab holds: %v", line)
	}
}

// TestSettingsMixedPortRowMatchesWhatTheCoresBind: the Mixed port row
// promised "HTTP proxy on this port · SOCKS proxy on port + 1" for every
// core. That is the Xray shape — xray_manager.go renders http on the port
// and socks-in on port+1 — while BuildSingBoxConfig renders ONE inbound of
// type "mixed", which serves both protocols on the one port, and mihomo's
// mixed-port does the same. A sing-box user reading the row hunts for a
// SOCKS listener that never exists, which is exactly the port confusion
// that costs a connect.
func TestSettingsMixedPortRowMatchesWhatTheCoresBind(t *testing.T) {
	src := settingsSrc(t)
	m := regexp.MustCompile(`key: 'mixed',.*?sub: '([^']*)'`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("Settings has no Mixed port row to check")
	}
	sub := m[1]
	if strings.Contains(sub, "HTTP proxy on this port · SOCKS proxy on port + 1") {
		t.Errorf("the row still states the Xray port shape as if it were every core's: %q", sub)
	}
	if !strings.Contains(sub, "Xray") {
		t.Errorf("the row never names the one core that does use port+1: %q", sub)
	}
	if regexp.MustCompile(`(?i)share|same port|one port`).FindString(sub) == "" {
		t.Errorf("the row never says the sing-box cores serve both protocols on the port: %q", sub)
	}
	// The control refuses 65535 (its max, and the clamp); saying so is
	// cheaper than letting the field silently drop the digit.
	if !strings.Contains(sub, "65534") {
		t.Errorf("the row hides the range the field accepts: %q", sub)
	}
}

// TestSettingsConnectionHeadDoesNotContradictItsRow: the Connection card
// header asserted "the OS proxy is set on every connect" while its own
// System-proxy switch — and app.go, which only auto-ensures the OS proxy
// when the flag is set — says the opposite. Two sentences in one card
// disagreeing is how a user ends up unsure which one the app obeys.
func TestSettingsConnectionHeadDoesNotContradictItsRow(t *testing.T) {
	src := settingsSrc(t)
	m := regexp.MustCompile(`key: 'connection',[\s\S]*?headSub: '([^']*)'`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("Settings has no Connection card to check")
	}
	if strings.Contains(strings.ToLower(m[1]), "os proxy is set on every connect") {
		t.Errorf("the Connection header still promises a proxy on every connect: %q", m[1])
	}
	if strings.Contains(strings.ToLower(m[1]), "proxy") {
		t.Errorf("the proxy belongs to its row, not the header, which cannot state the condition honestly: %q", m[1])
	}
}

// TestSettingsTunAdviceNeedsTunMode: the MTU row and the TUN stack select
// rendered on the Connection tab with TUN off. Both describe a virtual
// adapter that is not being created, so the panel spent its space on a
// mode the user had already turned off.
func TestSettingsTunAdviceNeedsTunMode(t *testing.T) {
	src := settingsSrc(t)

	i := strings.Index(src, `aria-label="MTU"`)
	if i < 0 {
		t.Fatal("the MTU row is gone from the Settings tab")
	}
	// The gate is the v-if nearest above the MTU row. It now lives on the
	// <template> wrapping the whole TUN group.
	open := strings.LastIndex(src[:i], "v-if=")
	if open < 0 {
		t.Fatal("cannot find the element holding the MTU row")
	}
	end := strings.Index(src[open:], ">")
	if end < 0 {
		t.Fatal("unterminated v-if above the MTU row")
	}
	tag := src[open : open+end]
	if !strings.Contains(tag, "tunEnabled") {
		t.Errorf("the MTU row renders with TUN off: %s", tag)
	}

	for _, key := range []string{"tunstack"} {
		line := regexp.MustCompile(`key: '` + key + `'[^\n]*`).FindString(src)
		if line == "" {
			t.Fatalf("Settings has no %q row", key)
		}
		if !strings.Contains(line, "show:") {
			t.Errorf("the %q row shows in every mode: %s", key, line)
		}
		if !strings.Contains(line, "tunEnabled") {
			t.Errorf("the %q row is not gated on TUN mode: %s", key, line)
		}
	}
}

// TestSettingsPortFieldKeepsItsPort: the number control parsed with
// parseInt(raw, 10) || 0 and then clamped, so clearing the field or typing
// "208oo" stored port 1 — a value validateMixedPort accepts, and a connect
// then dials a listener nobody configured. The row delegates to
// parsePortInput, which returns the previous port and a message.
func TestSettingsPortFieldKeepsItsPort(t *testing.T) {
	src := settingsSrc(t)
	if strings.Contains(src, "Math.min(65534, Math.max(1, parseInt") {
		t.Error("the number row still invents a port out of text it cannot parse")
	}
	if !strings.Contains(src, "parsePortInput(") {
		t.Error("the number row does not use parsePortInput")
	}
	ports := readFrontendSrc(t, "ports.ts")
	// The old shape was parseInt(raw, 10) || 0; it appears in this file
	// only as the bug being described, so the body is what gets checked.
	body := regexp.MustCompile(`(?s)export function parsePortInput\(.*?\n\}`).FindString(ports)
	if body == "" {
		t.Fatal("ports.ts no longer exports parsePortInput(...)")
	}
	if strings.Contains(body, "|| 0") || strings.Contains(body, "parseInt") {
		t.Error("parsePortInput still turns unparsable text into a port number")
	}
}

// TestSettingsClearsCountriesWithItsOwnDialog: the GeoIP "Clear" button
// opened window.confirm. WebView2 renders that as a browser box — the same
// defect that took the elevation prompt off window.confirm — and it is the
// only confirmation left in the tab, so the destructive action of all
// things arrived in the wrong chrome.
func TestSettingsClearsCountriesWithItsOwnDialog(t *testing.T) {
	src := settingsSrc(t)
	// Call syntax, not the name: the file explains in prose why the
	// browser box went away, and that sentence must not read as a bug.
	for _, native := range []string{"confirm('", "confirm(`", "window.confirm("} {
		if strings.Contains(src, native) {
			t.Errorf("the Settings tab still calls the browser dialog (%s)", native)
		}
	}
	if !strings.Contains(src, "useConfirmStore") {
		t.Error("the Settings tab does not use the app's confirm store")
	}
}

// TestSettingsAppearanceHeadMatchesItsRows: the Appearance card's header
// promised "Theme, window and sidebar". It has no window row — the stored
// windowStyle setting has no control anywhere — so the header advertises
// a knob the tab does not have, which is what sends a user looking for it.
func TestSettingsAppearanceHeadMatchesItsRows(t *testing.T) {
	src := settingsSrc(t)
	m := regexp.MustCompile(`key: 'appearance',[\s\S]*?headSub: '([^']*)'`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("Settings has no Appearance card to check")
	}
	if strings.Contains(strings.ToLower(m[1]), "window") {
		t.Errorf("the Appearance header offers a window control the card does not have: %q", m[1])
	}
}

func updatesAsyncFunction(t *testing.T, src, name string) string {
	t.Helper()
	body := regexp.MustCompile(`(?sm)async function ` + regexp.QuoteMeta(name) + `\([^\n]*\).*?\n\}$`).FindString(src)
	if body == "" {
		t.Fatalf("UpdatesPanel no longer defines async function %s", name)
	}
	return body
}

func TestSettingsUpdatesUsesOneSelectiveCheck(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("components", "UpdatesPanel.vue"))
	for _, want := range []string{
		`@click="checkSelected"`,
		`backend.checkUpdates(ids)`,
		`Check and Update`,
		`@click="checkAndUpdate"`,
		`@click="toggleCheck(c.id, c.checkEnabled)"`,
		`:aria-checked="c.checkEnabled"`,
		`const selectedIds = computed`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("UpdatesPanel is missing selective-check wiring %q", want)
		}
	}
	if strings.Contains(src, "checkOne(") || strings.Contains(src, `>Check</button>`) {
		t.Error("UpdatesPanel still has a per-row Check button routed through the global endpoint")
	}
	if strings.Contains(src, "backend.checkUpdates(selectedIds.value)") {
		t.Error("UpdatesPanel checks the live selection instead of its enabled-ID snapshot")
	}
	if n := strings.Count(src, `@click="checkSelected"`); n != 1 {
		t.Errorf("UpdatesPanel has %d Check buttons, want exactly one", n)
	}
	if n := strings.Count(src, `@click="checkAndUpdate"`); n != 1 {
		t.Errorf("UpdatesPanel has %d Check and Update buttons, want exactly one", n)
	}
	check := updatesAsyncFunction(t, src, "checkSelected")
	if strings.Count(check, "backend.checkUpdates(ids)") != 1 {
		t.Error("the selective Check action must await exactly one snapshot check")
	}
}

// Opening Settings → Updates lists the components from stored state only.
// The engine probes belong to the explicit Check / Check and Update press;
// if onMounted reaches either live method, the tab checks on open again.
func TestSettingsUpdatesDoesNotCheckOnOpen(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("components", "UpdatesPanel.vue"))

	load := updatesAsyncFunction(t, src, "load")
	if !strings.Contains(load, "backend.listUpdatablesCached()") {
		t.Error("the open path does not use the cached row list")
	}
	for _, forbidden := range []string{"backend.listUpdatables()", "backend.checkUpdates("} {
		if strings.Contains(load, forbidden) {
			t.Errorf("opening the panel still calls %s", forbidden)
		}
	}

	live := updatesAsyncFunction(t, src, "loadLive")
	if !strings.Contains(live, "backend.listUpdatables()") {
		t.Error("loadLive no longer refreshes the live Current value after an install")
	}

	mount := regexp.MustCompile(`(?s)onMounted\(\(\) => \{.*?\n\}\)`).FindString(src)
	if mount == "" {
		t.Fatal("UpdatesPanel no longer has an onMounted block")
	}
	for _, forbidden := range []string{"loadLive", "checkUpdates", "backend.listUpdatables()"} {
		if strings.Contains(mount, forbidden) {
			t.Errorf("onMounted still runs %q", forbidden)
		}
	}

	update := updatesAsyncFunction(t, src, "updateOne")
	if !strings.Contains(update, "await loadLive()") {
		t.Error("a completed install does not refresh the live Current value")
	}
}

func TestSettingsUpdatesOffersCancellationAndProxy(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("components", "UpdatesPanel.vue"))
	for _, want := range []string{
		`v-if="c.downloading"`,
		`@click="cancelDownload(c.id)"`,
		`backend.cancelUpdate(c.id)`,
		`@click="updateOne(c.id)"`,
		`Check and download via proxy`,
		`backend.updaterProxyEnabled()`,
		`backend.setUpdaterProxyEnabled(`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("UpdatesPanel is missing download control %q", want)
		}
	}
	update := updatesAsyncFunction(t, src, "updateOne")
	for _, want := range []string{
		`const cancelled = /download cancelled/i.test(errorText(error))`,
		`return !cancelled`,
	} {
		if !strings.Contains(update, want) {
			t.Errorf("UpdatesPanel does not report cancellation to the batch through %q", want)
		}
	}
}

func TestSettingsUpdatesBatchUsesSnapshotAndStopsOnCancellation(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("components", "UpdatesPanel.vue"))
	batch := updatesAsyncFunction(t, src, "checkAndUpdate")
	for _, want := range []string{
		`const ids = [...selectedIds.value]`,
		`await backend.checkUpdates(ids)`,
		`const selected = new Set(ids)`,
		`const candidates = rows.filter((c) => selected.has(c.id) && c.checkEnabled && c.updateAvail && !isManual(c))`,
		`for (const c of candidates)`,
		`if (!(await updateOne(c.id))) break`,
	} {
		if !strings.Contains(batch, want) {
			t.Errorf("UpdatesPanel batch is missing %q", want)
		}
	}
	if n := strings.Count(batch, "backend.checkUpdates(ids)"); n != 1 {
		t.Errorf("UpdatesPanel batch makes %d check calls, want exactly one", n)
	}
	if strings.Contains(batch, "checkSelected(") {
		t.Error("UpdatesPanel batch reuses the selective Check action instead of awaiting its own result")
	}
	if strings.Contains(batch, "Promise.all") {
		t.Error("UpdatesPanel batch still updates candidates in parallel")
	}
	snapshot := strings.Index(batch, `const ids = [...selectedIds.value]`)
	check := strings.Index(batch, "backend.checkUpdates(ids)")
	if snapshot < 0 || check < 0 || snapshot > check {
		t.Error("UpdatesPanel batch does not snapshot enabled IDs before checking them")
	}
	failure := regexp.MustCompile(`(?s)\} catch \(error\) \{(.*?)\n  \} finally`).FindStringSubmatch(batch)
	if len(failure) != 2 || !strings.Contains(failure[1], "return") {
		t.Error("a failed batch check must return without starting updates")
	}
	if len(failure) == 2 && strings.Contains(failure[1], "updateOne(") {
		t.Error("a failed batch check still reaches the update path")
	}
}

func TestSettingsUpdatesNekoGoRestartsWithoutInstallerHandling(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("components", "UpdatesPanel.vue"))
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	update := updatesAsyncFunction(t, src, "updateOne")
	for _, want := range []string{
		`id === 'nekogo'`,
		`NekoGo will restart to install the update.`,
	} {
		if !strings.Contains(update, want) {
			t.Errorf("UpdatesPanel is missing NekoGo update behavior %q", want)
		}
	}
	if strings.Contains(update, "id === 'gui'") {
		t.Error("UpdatesPanel still routes the app update through the legacy gui row")
	}
	for _, legacy := range []string{"installerPath", "openInstaller", "Open installer", "backend.openURL("} {
		if strings.Contains(src, legacy) {
			t.Errorf("UpdatesPanel still has legacy installer handling %q", legacy)
		}
	}
	if strings.Contains(types, "installerPath") {
		t.Error("the frontend UpdatableComponent type still carries installerPath")
	}
}

// TestSettingsTrayToggleExplainsItself: the tray and start-on-boot toggles
// reach Go directly, and their failure paths diverged — launch-at-login
// reported why, the tray toggle wrote console.error, which shows the user
// nothing but a switch that flips back by itself.
func TestSettingsTrayToggleExplainsItself(t *testing.T) {
	src := settingsSrc(t)
	body := regexp.MustCompile(`(?s)if \(field === 'closeToTray'\) \{.*?\n[ ]{2}\}`).FindString(src)
	if body == "" {
		t.Fatal("the tray toggle no longer has its own branch in flip()")
	}
	if strings.Contains(body, "console.error") {
		t.Error("a refused tray toggle still only logs to the console")
	}
	if !strings.Contains(body, "saveErr.value") {
		t.Error("a refused tray toggle gives the user no message")
	}
}

// TestSettingsTunGroupReachesThePanel: the engine now reads a settings
// group (tun_config.go) instead of constants, so the panel has to offer
// it — an MTU you cannot lower on a link that needs it, or a TUN address
// you cannot move off a collision, is the same dead end as the setting
// that never existed. And the whole group is dead weight with TUN off.
func TestSettingsTunGroupReachesThePanel(t *testing.T) {
	src := settingsSrc(t)
	block := regexp.MustCompile(`(?s)<template v-if="tab === 'connection' && s\.tunEnabled">.*?</template>`).FindString(src)
	if block == "" {
		t.Fatal("Settings has no TUN group gated on tunEnabled")
	}
	for _, field := range []string{
		"s.tunMTU", "s.tunAutoRoute", "s.tunStrictRoute",
		"s.tunEnableIPv6", "s.tunAddress", "s.tunIcmp",
	} {
		if !strings.Contains(block, field) {
			t.Errorf("the TUN group does not render %s", field)
		}
	}
	// The excluded routes take a list, and a list needs its own control.
	if !strings.Contains(block, "s.tunRouteExclude") {
		t.Error("the TUN group offers no way to exclude a route")
	}
}

// TestSettingsTunHintNamesTheSetting: the verbose stall paragraph was
// removed; the MTU row itself states the bounds and default next to its
// control and the old misleading pointer to Advanced config stays gone.
func TestSettingsTunHintNamesTheSetting(t *testing.T) {
	src := settingsSrc(t)
	if strings.Contains(src, "NekoGo renders 1400") {
		t.Error("the TUN hint still states an MTU the renderer does not use")
	}
	if strings.Contains(src, "try lowering the MTU") {
		t.Error("the removed TUN stall paragraph is back in the Settings tab")
	}
	if !strings.Contains(src, "1280-65535, default 1350") {
		t.Error("the MTU row no longer states its bounds and default")
	}
}

// TestSettingsMtuIsNotCheckedAsAPort: the generic number setter validates
// a port (1-65534) and labels the error "Mixed port". Reusing it for an
// MTU would refuse 9000 as "must be 1-65534"? no — it would accept
// anything a port accepts and tell the user they got the port wrong.
// The MTU needs its own bound and its own name in the message.
func TestSettingsMtuIsNotCheckedAsAPort(t *testing.T) {
	src := settingsSrc(t)
	body := regexp.MustCompile(`(?s)async function setTunMTU\(.*?\n[ ]{2}\}`).FindString(src)
	if body == "" {
		t.Fatal("the MTU row has no setter of its own")
	}
	if strings.Contains(body, "parsePortInput") {
		t.Error("the MTU row validates through the port parser")
	}
	// The bounds are the engine's own (tun_config.go: 1280-65535), and
	// the default it shows is what singbox_manager.go renders.
	for _, def := range []string{`TUN_MTU_MIN = 1280`, `TUN_MTU_MAX = 65535`, `TUN_MTU_DEFAULT = 1350`} {
		if !strings.Contains(src, def) {
			t.Errorf("the panel does not define %s", def)
		}
	}
	for _, name := range []string{"TUN_MTU_MIN", "TUN_MTU_MAX"} {
		if !strings.Contains(body, name) {
			t.Errorf("setTunMTU does not enforce %s", name)
		}
	}
}

// TestSettingsTunPoolsMatchTheEngines: the dropdowns and
// gui/tun_config.go must offer the same addresses. A list that drifts
// shows the user a network the renderer would happily have accepted and
// hides the one that resolves their collision.
func TestSettingsTunPoolsMatchTheEngines(t *testing.T) {
	goSrc := readLocalSrc(t, "tun_config.go")
	fe := settingsSrc(t)
	for goVar, feConst := range map[string]string{
		"tunIPv4Options": "TUN_V4",
		"tunIPv6Options": "TUN_V6",
	} {
		want := quotedEntries(t, goSrc, goVar)
		got := quotedEntries(t, fe, feConst)
		if len(want) == 0 {
			t.Fatalf("%s not found in tun_config.go", goVar)
		}
		if strings.Join(want, ",") != strings.Join(got, ",") {
			t.Errorf("%s drift: engine %v, panel %v", goVar, want, got)
		}
	}
}

// quotedEntries reads the quoted strings of one list literal, from
// `var X = []string{` (Go) or `const X = [` (TS) down to the line holding
// only its closing brace. Reading to that line rather than to the first
// bracket keeps the helper usable on both sources; a list reformatted onto
// one line stops matching, which the callers report as "not found".
func quotedEntries(t *testing.T, src, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?s)(?:var|const) ` + regexp.QuoteMeta(name) + `.*?\n[\]}]`).FindString(src)
	if m == "" {
		return nil
	}
	var out []string
	for _, q := range regexp.MustCompile(`["']([^"'\n]+)["']`).FindAllStringSubmatch(m, -1) {
		out = append(out, q[1])
	}
	return out
}

// TestSettingsFrontendCarriesTheTunGroup: Wails hands the panel the
// generated type; a field the frontend type does not know is a row that
// cannot bind, and vue-tsc is the only thing that says so.
func TestSettingsFrontendCarriesTheTunGroup(t *testing.T) {
	src := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	for _, field := range []string{
		"tunMTU", "tunAddress", "tunAddress6", "tunEnableIPv6",
		"tunAutoRoute", "tunStrictRoute", "tunRouteExclude", "tunIcmp",
	} {
		// Unset means "render what NekoGo always rendered", so every one
		// of them is optional in the type — and an optional field is
		// written `name?:`, which a search for `name:` misses.
		if !strings.Contains(src, field+"?:") {
			t.Errorf("the frontend Settings type has no %q field", field)
		}
	}
	// One of them is three-valued: unset and false are different answers
	// to the renderer, so the frontend mirror of DefaultSettings has to
	// state it instead of leaving it undefined.
	if !strings.Contains(src, "tunAutoRoute: true") {
		t.Error("the frontend defaults do not state auto-route")
	}
}

// TestSettingsColoredTextOptionIsWired: Appearance carries the opt-in
// readable colored-text toggle, its persisted setting is mirrored on the
// frontend, and the <html> class is applied on load and every settings
// replacement (toggle, backup restore, reset).
func TestSettingsColoredTextOptionIsWired(t *testing.T) {
	panel := settingsSrc(t)
	appearance := regexp.MustCompile(`key: 'appearance'[\s\S]*?key: 'geoip'`).FindString(panel)
	if appearance == "" {
		t.Fatal("Settings has no Appearance block")
	}
	if !strings.Contains(appearance, "field: 'coloredText'") {
		t.Error("Appearance has no colored-text toggle row")
	}
	if !regexp.MustCompile(`type BoolKey = [^\n]*'coloredText'`).MatchString(panel) {
		t.Error("coloredText is not accepted as a BoolKey toggle field")
	}
	types := readFrontendSrc(t, filepath.Join("types", "index.ts"))
	if !strings.Contains(types, "coloredText?: boolean") || !strings.Contains(types, "coloredText: false") {
		t.Error("frontend Settings/defaultSettings do not mirror coloredText")
	}
	theme := readFrontendSrc(t, "theme.ts")
	if !strings.Contains(theme, "colored-text") || !strings.Contains(theme, "syncColoredTextClass") {
		t.Error("theme.ts has no colored-text class sync helper")
	}
	app := readFrontendSrc(t, "App.vue")
	if strings.Count(app, "syncColoredTextClass") < 3 {
		t.Error("App.vue does not apply the colored-text class on startup and watcher")
	}
	css := readFrontendSrc(t, filepath.Join("styles", "theme.css"))
	if !strings.Contains(css, ":root.colored-text") || !strings.Contains(css, ":root.dark.colored-text") {
		t.Error("theme.css has no colored-text palette for both themes")
	}
	backend := readLocalSrc(t, "types.go")
	if !strings.Contains(backend, `ColoredText bool`) || !strings.Contains(backend, `json:"coloredText"`) {
		t.Error("backend Settings has no persisted ColoredText field")
	}
}
