package main

// Aether argument building and profile normalization, ported from
// PattNG's AetherCoreManager.buildArguments and AetherFmt.normalize.
// The core CLI (CluvexStudio/aether) is shared with PattNG, so the
// arguments built here must match its word for word.

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// aetherSettingValue reads a setting value as an option value of the
// core: null when it is blank or starts with '-'. One that read as an
// option of its own would break wherever the app looks options up word
// by word (AetherCoreManager.settingValue).
func aetherSettingValue(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "-") {
		return "", false
	}
	return v, true
}

// aetherMasqueOverHTTP2 reports whether a tunnel over MASQUE runs over
// HTTP/2: chosen so, or carried by Tor or Psiphon around it, which take
// TCP alone (AetherCoreManager.masqueOverHttp2).
func aetherMasqueOverHTTP2(protocol, transport, tor, psiphon string) bool {
	return aetherIsOverMasque(protocol) &&
		(transport == "h2" || tor == "reverse" || psiphon == "reverse")
}

// buildAetherArguments builds the core's command line for [p] with the
// engine listening on [port] — the direct port of PattNG's
// AetherCoreManager.buildArguments with scan=false (NekoGo has no scan
// UI; the core's own --scan arguments come from the settings alone).
func buildAetherArguments(p *Profile, port int) []string {
	cfg := p.Aether
	protocol := aetherProtocolDefault(cfg.Protocol)
	tor := aetherEnumDefault(aetherTors, cfg.Tor, "off")
	psiphon := aetherEnumDefault(aetherPsiphons, cfg.Psiphon, "off")
	// The listener the app dials takes [port]: Psiphon's or Tor's when
	// one runs inside the tunnel, else the tunnel's own. The rest take
	// the ports after it in the order: the tunnel's own, then Tor's,
	// then Psiphon's. Psiphon around the tunnel is the exception:
	// nothing of the app dials its listener and the core takes the
	// port the Psiphon client reports.
	dialsPsiphon := psiphon == "chain"
	dialsTor := tor == "chain" && !dialsPsiphon
	next := port + 1
	// takeNext hands out the cursor's current value and then advances it,
	// exactly like the reference's `next++`. Handing out a pointer to the
	// cursor instead made every listener that took one read the LAST
	// number allocated rather than its own.
	takeNext := func() int {
		v := next
		next++
		return v
	}
	own := port
	if dialsPsiphon || dialsTor {
		own = takeNext()
	}
	var torBind, psiphonBind *int
	switch tor {
	case "chain":
		if dialsTor {
			p := port
			torBind = &p
		} else {
			v := takeNext()
			torBind = &v
		}
	case "reverse":
		v := takeNext()
		torBind = &v
	}
	switch psiphon {
	case "chain":
		if dialsPsiphon {
			p := port
			psiphonBind = &p
		} else {
			v := takeNext()
			psiphonBind = &v
		}
	case "reverse":
		z := 0 // the core takes the port the Psiphon client reports
		psiphonBind = &z
	}

	args := []string{aetherFlagBind, fmt.Sprintf("%s:%d", aetherLoopback, own)}
	if psiphon != "only" && tor != "only" {
		args = append(args, "--protocol", aetherProtocolCore(protocol))
		// goool has meant WireGuard over MASQUE since aether 2.3.0;
		// WARP-in-WARP is the classic gool, asked for by name.
		if protocol == "gool" {
			args = append(args, "--gool-classic")
		}
		args = append(args, "--scan", aetherEnumDefault(aetherScanModes, cfg.ScanMode, "balanced"))
		// Automatic obfuscation is the core's own choice per protocol;
		// MASQUE over HTTP/2 takes none at all (obfuscation shapes the
		// UDP of WireGuard and HTTP/3 alone).
		transport := aetherEnumDefault(aetherTransports, cfg.Transport, "h3")
		if ob := aetherEnumDefault(aetherObfuscations, cfg.Obfuscation, "auto"); ob != "auto" && !aetherMasqueOverHTTP2(protocol, transport, tor, psiphon) {
			args = append(args, "--noize", ob)
		}
		args = append(args, "--ip", aetherEnumDefault(aetherIPVersions, cfg.IPVersion, "v4"))
		if v, ok := aetherSettingValue(cfg.DNS); ok {
			args = append(args, "--dns", v)
		}
		if v, ok := aetherSettingValue(cfg.ExitLoc); ok {
			args = append(args, "--exit-loc", v)
		}
		// The server name the MASQUE handshakes present. aether 2.3.0
		// shipped MASQUE without --masque-sni, but 2.4.0 brought it back
		// (www.cloudflare.com is its default) and 2.5.0 takes a list of
		// names, so an override is forwarded on either transport.
		// normalizeMasqueSNI drops the default, and an old profile that
		// still carries it is no different from saying nothing.
		if aetherIsOverMasque(protocol) {
			if v, ok := aetherSettingValue(cfg.MasqueSNI); ok && v != aetherMasqueSNI {
				if names, err := aetherMasqueSNINames(v); err == nil {
					if len(names) == 1 && names[0] == aetherMasqueSNI {
						// the core default; no override needed
					} else {
						args = append(args, "--masque-sni", strings.Join(names, ","))
					}
				}
			}
		}
		if aetherIsOverMasque(protocol) && transport == "h2" {
			args = append(args, "--h2")
			// The ClientHello of the MASQUE handshake and of the calls
			// to the WARP API; without the flag both send whole. Said
			// only when asked: the core fragments by default because
			// Iran's firewall resets a whole ClientHello whose SNI ends
			// in cloudflareclient.com, and --no-fragment would turn that
			// defence off on every profile that never touched the setting
			// (PattN AetherArgs.kt:247 has no else branch either).
			if cfg.Fragment {
				args = append(args, "--fragment")
				if r, ok := aetherRangeParse(cfg.FragmentSz, aetherFragmentSizeBounds); ok {
					args = append(args, "--fragment-size", r.String())
				}
				if r, ok := aetherRangeParse(cfg.FragmentDl, aetherFragmentDelayBounds); ok {
					args = append(args, "--fragment-delay", r.String())
				}
			}
		}
		// Encrypted Client Hello hides the server name of the MASQUE
		// handshake, with the key of the ECH domain's HTTPS record,
		// asked of the ECH resolver.
		if aetherIsOverMasque(protocol) && cfg.Ech {
			args = append(args, "--ech", "auto")
			if v, ok := aetherSettingValue(cfg.EchDNS); ok {
				args = append(args, "--ech-dns", v)
			} else {
				args = append(args, "--ech-dns", aetherECHDNS)
			}
			if v, ok := aetherSettingValue(cfg.EchDomain); ok {
				args = append(args, "--ech-domain", v)
			} else {
				args = append(args, "--ech-domain", aetherECHDomain)
			}
		}
		// The ClientHello of the MASQUE handshakes and of the WARP API
		// and ECH key lookups.
		if aetherIsOverMasque(protocol) {
			args = append(args, aetherFingerprintArguments(aetherFingerprintDefault(cfg.Fingerprint))...)
		}
		if protocol == "wg-over-masque" {
			// The outer hop is a MASQUE gateway; the inner one is the
			// WireGuard endpoint dialled inside the tunnel.
			if ep, ok := aetherEndpointParse(cfg.WiwOuter); ok {
				args = append(args, "--peer", aetherEndpointString(ep))
			}
			if ep, ok := aetherEndpointParse(cfg.WiwInner); ok {
				args = append(args, "--gool-peer", aetherEndpointString(ep))
			}
		} else if aetherIsTwoHops(protocol) {
			hop := "--wiw"
			if protocol == "mim" {
				hop = "--mim"
			}
			outer, okOuter := aetherEndpointParse(cfg.WiwOuter)
			inner, okInner := aetherEndpointParse(cfg.WiwInner)
			if okOuter {
				args = append(args, hop+"-outer", aetherEndpointString(outer))
			}
			if okInner {
				args = append(args, hop+"-inner", aetherEndpointString(inner))
			}
			if !okOuter && !okInner {
				args = append(args, hop+"-scan")
			}
		} else if ep, ok := aetherEndpointOf(p.Address, strconv.Itoa(p.Port)); ok {
			args = append(args, "--peer", aetherEndpointString(ep))
		}
		args = append(args, "--quick-reconnect")
	}

	switch tor {
	case "off":
	case "chain":
		args = append(args, "--tor")
	case "reverse":
		args = append(args, "--tor-reverse")
	case "only":
		args = append(args, "--tor-only")
	}
	if torBind != nil {
		args = append(args, aetherFlagTorBind, fmt.Sprintf("%s:%d", aetherLoopback, *torBind))
	}
	if tor != "off" {
		args = append(args, torOptionArgs(cfg.TorBridges, cfg.TorBridgeLines, cfg.TorRelays)...)
	}

	switch psiphon {
	case "off":
	case "chain":
		args = append(args, "--psiphon")
	case "reverse":
		args = append(args, "--psiphon-reverse")
	case "only":
		args = append(args, "--psiphon-only")
	}
	if psiphonBind != nil {
		args = append(args, aetherFlagPsiphonBind, fmt.Sprintf("%s:%d", aetherLoopback, *psiphonBind))
	}
	if psiphon != "off" {
		args = append(args, psiphonOptionArgs(cfg.PsiphonMode, cfg.PsiphonCDN, cfg.PsiphonSNI, cfg.PsiphonSets, cfg.PsiphonRegn)...)
		args = append(args, psiphonBundledArgs(cfg.PsiphonBundledList)...)
	}
	return args
}

// aetherConnectSnapshot is what the engine itself reported on its way to
// readiness: the listener it bound, the endpoint(s) it actually selected
// and the settings it logged as effective. Empty fields mean the engine
// said nothing (a fake or quiet run), so the summary falls back to the
// command line and the core's own defaults.
type aetherConnectSnapshot struct {
	Bind     string
	Endpoint string
	Inner    string
	SNI      string
	Scan     string
	Obf      string
	IP       string
}

// aetherConnectFacts collects those facts line by line from the engine's
// stdout/stderr. One instance belongs to one spawn, so an older child
// still draining its pipe cannot write into the newer run's summary.
type aetherConnectFacts struct {
	mu  sync.Mutex
	cur aetherConnectSnapshot
}

var (
	aetherConnectBindRe         = regexp.MustCompile(`socks5 server listening on (\S+)`)
	aetherConnectMasqueRe       = regexp.MustCompile(`selected MASQUE gateway (\S+)`)
	aetherConnectWGRe           = regexp.MustCompile(`selected WireGuard endpoint (\S+)`)
	aetherConnectForcedRe       = regexp.MustCompile(`using forced peer (\S+)`)
	aetherConnectEdgeRe         = regexp.MustCompile(`using cloudflare edge (\S+)(?: \(outer\) and (\S+) \(inner\))?`)
	aetherConnectMimRe          = regexp.MustCompile(`masque-in-masque ready: (\S+) \(outer\) and (\S+) \(inner\)`)
	aetherConnectGoolRe         = regexp.MustCompile(`gool ready: masque (\S+) carries wireguard (\S+)`)
	aetherConnectGoolRememberRe = regexp.MustCompile(`gool remembers (\S+) as its wireguard endpoint`)
	aetherConnectInnerRe        = regexp.MustCompile(`inner endpoint (\S+) tunneled through outer warp via (\S+)`)
	aetherConnectAssignedRe     = regexp.MustCompile(`(?:the )?assigned endpoint (\S+) works`)
	aetherConnectCachedGwRe     = regexp.MustCompile(`cached gateway (\S+) still works`)
	aetherConnectCachedEpRe     = regexp.MustCompile(`cached endpoint (\S+) still works`)
	aetherConnectBestRe         = regexp.MustCompile(`best gateway (\S+) rtt=`)
	aetherConnectScanRe         = regexp.MustCompile(`\[\*\] (?:wireguard )?scan mode=(\S+) ip=(\S+)`)
	aetherConnectScanSNIRe      = regexp.MustCompile(`\bsni=(\S+)`)
	aetherConnectObfRe          = regexp.MustCompile(`\[\+\] (?:obfuscation profile|aethernoize primary profile|aethernoize profile): (\S+)`)
)

// aetherConnectEndpointToken validates an endpoint token printed by the
// core and returns its canonical form, empty when it is not host:port.
func aetherConnectEndpointToken(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), ".,;)")
	ep, ok := aetherEndpointParse(raw)
	if !ok {
		return ""
	}
	return aetherEndpointString(ep)
}

func (f *aetherConnectFacts) observe(line string) {
	if f == nil || line == "" {
		return
	}
	var bind, endpoint, inner, sni, scan, obf, ip string
	if m := aetherConnectBindRe.FindStringSubmatch(line); m != nil {
		bind = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectMasqueRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectWGRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectForcedRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectEdgeRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
		if len(m) > 2 && m[2] != "" {
			inner = aetherConnectEndpointToken(m[2])
		}
	}
	if m := aetherConnectMimRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
		inner = aetherConnectEndpointToken(m[2])
	}
	if m := aetherConnectGoolRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
		inner = aetherConnectEndpointToken(m[2])
	}
	if m := aetherConnectGoolRememberRe.FindStringSubmatch(line); m != nil {
		inner = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectInnerRe.FindStringSubmatch(line); m != nil {
		inner = aetherConnectEndpointToken(m[1])
		endpoint = aetherConnectEndpointToken(m[2])
	}
	if m := aetherConnectAssignedRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectCachedGwRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectCachedEpRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectBestRe.FindStringSubmatch(line); m != nil {
		endpoint = aetherConnectEndpointToken(m[1])
	}
	if m := aetherConnectScanRe.FindStringSubmatch(line); m != nil {
		scan = aetherConnectScanWord(m[1])
		ip = aetherConnectIPWord(m[2])
		if s := aetherConnectScanSNIRe.FindStringSubmatch(line); s != nil {
			sni = aetherConnectSNIValue(s[1])
		}
	}
	if m := aetherConnectObfRe.FindStringSubmatch(line); m != nil {
		obf = aetherConnectObfWord(m[1])
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if bind != "" {
		f.cur.Bind = bind
	}
	if endpoint != "" {
		f.cur.Endpoint = endpoint
	}
	if inner != "" {
		f.cur.Inner = inner
	}
	if sni != "" {
		f.cur.SNI = sni
	}
	if scan != "" {
		f.cur.Scan = scan
	}
	if obf != "" {
		f.cur.Obf = obf
	}
	if ip != "" {
		f.cur.IP = ip
	}
}

func (f *aetherConnectFacts) snapshot() aetherConnectSnapshot {
	if f == nil {
		return aetherConnectSnapshot{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cur
}

// waitBind gives the pipe reader a moment to deliver the engine's last
// startup lines after its listener already answers. The core prints its
// selected endpoint and "socks5 server listening on <addr>" just before
// serving, so without this the summary could race ahead of them.
func (f *aetherConnectFacts) waitBind(timeout time.Duration) {
	if f == nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for {
		if f.snapshot().Bind != "" || time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func aetherConnectScanWord(v string) string {
	v = strings.TrimSpace(v)
	if v == "stealth" {
		return "verified"
	}
	return aetherEnumDefault(aetherScanModes, v, "")
}

func aetherConnectObfWord(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v == "auto" {
		return ""
	}
	return aetherEnumDefault(aetherObfuscations, v, "")
}

func aetherConnectIPWord(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "v4", "ipv4", "4":
		return "v4"
	case "v6", "ipv6", "6":
		return "v6"
	case "both", "dual":
		return "both"
	}
	return ""
}

func aetherConnectSNIValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "auto") {
		return ""
	}
	names, err := aetherMasqueSNINames(raw)
	if err != nil || len(names) == 0 {
		return ""
	}
	return strings.Join(names, ",")
}

// aetherConnectProtocol reads the protocol word the core runs from the
// argv: --protocol or its shortcut flags, last one wins, core default
// MASQUE.
func aetherConnectProtocol(args []string) string {
	proto := "masque"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--protocol":
			if i+1 < len(args) {
				i++
				proto = aetherEnumDefault([]string{"masque", "wg", "gool", "mim"}, args[i], "masque")
			}
		case "--masque":
			proto = "masque"
		case "--wg":
			proto = "wg"
		case "--gool", "--wiw":
			proto = "gool"
		case "--mim", "--masque-in-masque":
			proto = "mim"
		}
	}
	return proto
}

func aetherConnectFlag(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f {
				return true
			}
		}
	}
	return false
}

// aetherConnectClassicGool reports whether a gool run is the older
// WireGuard-in-WireGuard shape instead of WireGuard over MASQUE.
func aetherConnectClassicGool(args []string, proto string) bool {
	if proto != "gool" {
		return false
	}
	return aetherConnectFlag(args, "--gool-classic") ||
		aetherConnectFlag(args, "--wiw-outer", "--wiw-inner", "--wiw-peers", "--wiw-scan")
}

// aetherConnectLabel names the running protocol the way the profile UI
// does, adding /h2 where MASQUE rides HTTP/2.
func aetherConnectLabel(args []string, proto string) (label string, overMasque bool) {
	h2 := aetherConnectFlag(args, "--h2", "--http2")
	switch proto {
	case "gool":
		if aetherConnectClassicGool(args, proto) {
			return "gool", false
		}
		if h2 {
			return "wg-over-masque/h2", true
		}
		return "wg-over-masque", true
	case "mim":
		if h2 {
			return "mim/h2", true
		}
		return "mim", true
	case "masque":
		if h2 {
			return "masque/h2", true
		}
		return "masque", true
	default:
		return "wg", false
	}
}

func aetherConnectBind(args []string, listen int, captured string) string {
	bind := ""
	if v, ok := aetherValueAfter(args, aetherListenerFlagOf(args)); ok {
		bind = strings.TrimSpace(v)
	}
	if bind == "" || (strings.HasSuffix(bind, ":0") && captured != "") {
		if captured != "" {
			bind = captured
		}
	}
	if (bind == "" || strings.HasSuffix(bind, ":0")) && listen > 0 {
		bind = fmt.Sprintf("%s:%d", aetherLoopback, listen)
	}
	if bind == "" {
		return "-"
	}
	return bind
}

func aetherConnectPeerPair(args []string, flag string) (outer, inner string) {
	v, ok := aetherValueAfter(args, flag)
	if !ok {
		return "", ""
	}
	parts := strings.SplitN(v, ",", 2)
	outer = aetherConnectEndpointToken(parts[0])
	if len(parts) > 1 {
		inner = aetherConnectEndpointToken(parts[1])
	}
	return outer, inner
}

// aetherConnectFallbackEndpoints reads endpoints the command line pins,
// used only when the engine has not named one itself (a fake or quiet
// run). Scan-started runs return empty and the summary reports "-"
// rather than inventing an endpoint.
func aetherConnectFallbackEndpoints(args []string, proto string) (outer, inner string) {
	first := func(names ...string) string {
		for _, n := range names {
			if v, ok := aetherValueAfter(args, n); ok {
				if ep := aetherConnectEndpointToken(v); ep != "" {
					return ep
				}
			}
		}
		return ""
	}
	switch proto {
	case "mim":
		outer, inner = aetherConnectPeerPair(args, "--mim-peers")
		if outer == "" {
			outer = first("--mim-outer")
		}
		if inner == "" {
			inner = first("--mim-inner")
		}
	case "gool":
		if aetherConnectClassicGool(args, proto) {
			outer, inner = aetherConnectPeerPair(args, "--wiw-peers")
			if outer == "" {
				outer = first("--wiw-outer", "--wg-peer")
			}
			if inner == "" {
				inner = first("--wiw-inner", "--gool-peer")
			}
		} else {
			outer = first("--peer", "--h2-peer")
			inner = first("--gool-peer")
		}
	case "masque":
		outer = first("--peer", "--h2-peer")
	case "wg":
		outer = first("--peer", "--wg-peer")
	}
	return outer, inner
}

// aetherRunEndpoint returns the canonical outer endpoint an engine run
// actually dials: what the core reported when it named one, otherwise the
// endpoint the command line pins. Empty for scan-started runs that named
// neither. The connect log and the country stamp both read this value so
// they agree with the process carrying traffic.
func aetherRunEndpoint(args []string, facts aetherConnectSnapshot) string {
	if ep := aetherConnectEndpointToken(facts.Endpoint); ep != "" {
		return ep
	}
	outer, _ := aetherConnectFallbackEndpoints(args, aetherConnectProtocol(args))
	return outer
}

// aetherConnectSummary renders the one-line report of an engine run made
// from an Aether profile: the bind endpoint the app dials, the remote
// endpoint(s) the engine actually selected, the protocol it runs and the
// effective MASQUE SNI, scan mode, obfuscation and IP version.
//
// Values come from the engine's own output when it named them, otherwise
// from the argv handed to the core and the core's real defaults (not the
// UI's "auto" placeholder). The line can therefore never disagree with
// the process that is serving traffic.
func aetherConnectSummary(args []string, listen int, facts aetherConnectSnapshot) string {
	proto := aetherConnectProtocol(args)
	label, overMasque := aetherConnectLabel(args, proto)
	bind := aetherConnectBind(args, listen, facts.Bind)

	_, fbInner := aetherConnectFallbackEndpoints(args, proto)
	outer := aetherRunEndpoint(args, facts)
	if outer == "" {
		outer = "-"
	}
	path := bind + " -> " + outer
	if proto == "gool" || proto == "mim" {
		inner := facts.Inner
		if inner == "" {
			inner = fbInner
		}
		if inner == "" {
			inner = "-"
		}
		path += " -> " + inner
	}

	sni := "-"
	if overMasque {
		sni = aetherConnectSNIValue(facts.SNI)
		if sni == "" {
			if raw, ok := aetherValueAfter(args, "--masque-sni"); ok {
				sni = aetherConnectSNIValue(raw)
			}
		}
		if sni == "" {
			sni = aetherMasqueSNI
		}
	}

	scan := aetherConnectScanWord(facts.Scan)
	if scan == "" {
		scan = "balanced"
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--scan":
				if i+1 < len(args) {
					i++
					if v := aetherConnectScanWord(args[i]); v != "" {
						scan = v
					}
				}
			case "--turbo":
				scan = "turbo"
			case "--balanced":
				scan = "balanced"
			case "--thorough":
				scan = "thorough"
			case "--verified", "--stealth":
				scan = "verified"
			case "--ironclad":
				scan = "ironclad"
			}
		}
	}

	obf := aetherConnectObfWord(facts.Obf)
	if obf == "" {
		if raw, ok := aetherValueAfter(args, "--noize"); ok {
			obf = aetherConnectObfWord(raw)
		}
	}
	if obf == "" {
		if proto == "masque" || proto == "mim" {
			obf = "firewall"
		} else {
			obf = "balanced"
		}
	}

	ip := aetherConnectIPWord(facts.IP)
	if ip == "" {
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--ip":
				if i+1 < len(args) {
					i++
					if v := aetherConnectIPWord(args[i]); v != "" {
						ip = v
					}
				}
			case "-4":
				ip = "v4"
			case "-6":
				ip = "v6"
			case "--dual":
				ip = "both"
			}
		}
		if ip == "" {
			ip = "v4"
		}
	}

	return fmt.Sprintf("%s (%s) sni=%s scan=%s obf=%s ip=%s", path, label, sni, scan, obf, ip)
}

// psiphonOptionArgs renders the Psiphon shape flags both Psiphon paths
// pass to aether.exe: an Aether profile's own settings (above) and the
// Chain tab's global options (psiphon-only runs have no profile to
// read). Sharing one renderer is the point — a flag one path emitted
// and the other did not would make the Chain tab change one leg's
// behaviour in silence.
func psiphonOptionArgs(mode, cdnIPs, cdnSNI, cdnSets, region string) []string {
	shape := aetherEnumDefault(aetherPsiphonModes, mode, "auto")
	args := []string{"--psiphon-mode", shape}
	// The CDN lists feed the fronted transports alone; the server
	// names count only beside an IP list of one's own.
	cdn, hasIPs := "", false
	if v, ok := aetherSettingValue(cdnIPs); ok && shape != "direct" {
		cdn, hasIPs = v, true
		args = append(args, "--psiphon-cdn-ips", cdn)
	}
	if hasIPs {
		if v, ok := aetherSettingValue(cdnSNI); ok {
			args = append(args, "--psiphon-cdn-sni", v)
		}
	}
	if shape != "direct" {
		if sets := aetherCdnSetJoin(cdnSets); sets != "" {
			args = append(args, "--psiphon-cdn-sets", sets)
		}
	}
	if v, ok := aetherSettingValue(region); ok {
		args = append(args, "--psiphon-region", v)
	}
	return args
}

// torOptionArgs renders the Tor shape flags both Tor paths pass to
// aether.exe: an Aether profile's own settings (above) and the Chain
// tab's global options (tor-only runs have no profile to read). Sharing
// one renderer is the point — a flag one path emitted and the other did
// not would make the Chain tab change one leg's behaviour in silence.
func torOptionArgs(bridges, bridgeLines, relays string) []string {
	var args []string
	// Told nothing, the core tries Tor plainly and turns to fetched
	// bridges where Tor is blocked.
	shape := aetherEnumDefault(aetherTorBridges, bridges, "auto")
	switch shape {
	case "auto":
	case "first":
		args = append(args, "--tor-bridges")
	case "never":
		args = append(args, "--no-tor-bridges")
	case "own":
		for _, line := range aetherBridgeLines(bridgeLines) {
			if v, ok := aetherSettingValue(line); ok {
				args = append(args, "--tor-bridge", v)
			}
		}
	}
	// Where fetched bridges come from; with the profile's own lines, or
	// none at all, nothing is fetched.
	if shape == "auto" || shape == "first" {
		if r := aetherEnumDefault(aetherTorRelays, relays, "auto"); r != "auto" {
			args = append(args, "--tor-relays", r)
		}
	}
	return args
}

// bridgeLinesIdleNote is what torOptionArgs left out, in the run's own
// words: the Chain tab keeps its bridge lines whatever Bridges says, and
// only own passes them, so a tab moved off own after a paste — or left
// there because the lines were typed before the shape was chosen — runs
// a Tor the user believes they have bridged and waits the whole
// readiness budget on a directory fetch this network truncates. The
// reason is read back out of [argv] rather than out of the settings so
// it cannot disagree with what is actually being run. Empty means the
// run has nothing to explain.
func bridgeLinesIdleNote(argv []string, lines string) string {
	if aetherTorModeOf(argv) == "off" || containsStr(argv, "--tor-bridge") {
		return ""
	}
	n := len(aetherBridgeLines(lines))
	if n == 0 {
		return ""
	}
	why := "auto, which waits for plain Tor to fail and then fetches its own"
	switch {
	case containsStr(argv, "--no-tor-bridges"):
		why = "never, which dials plain relays and takes no bridges at all"
	case containsStr(argv, "--tor-bridges"):
		why = "first, which always starts over bridges the engine fetched"
	}
	take := "lines"
	if n == 1 {
		take = "line"
	}
	return fmt.Sprintf("this run takes none of the %d bridge %s saved: Bridges is %s. "+
		"Set it to own to hand them to the engine.", n, take, why)
}

// normalizeChainTor canonicalizes the Chain tab's Tor options the way
// normalizeChainPsiphon does Psiphon's: aether's enums matched
// case-sensitively, so an unknown spelling falls back to the default
// rather than reaching the core, and the bridge lines keep the shape a
// torrc uses (one per line) with the editor's line endings removed.
// Called from SaveSettings, so a bad value never reaches a chain run.
func normalizeChainTor(cfg *Settings) error {
	cfg.ChainTorBridges = aetherEnumDefault(aetherTorBridges, strings.TrimSpace(cfg.ChainTorBridges), "auto")
	cfg.ChainTorRelays = aetherEnumDefault(aetherTorRelays, strings.TrimSpace(cfg.ChainTorRelays), "auto")
	cfg.ChainTorBridgeLines = strings.TrimSpace(
		strings.ReplaceAll(cfg.ChainTorBridgeLines, "\r\n", "\n"))
	if len(cfg.TorBridgeSources) > 0 {
		seen := map[string]bool{}
		var out []string
		for _, raw := range cfg.TorBridgeSources {
			u := strings.TrimSpace(raw)
			if u == "" || seen[u] {
				continue
			}
			parsed, err := url.Parse(u)
			if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" {
				return fmt.Errorf("Tor bridge source %q is not an https:// URL", raw)
			}
			seen[u] = true
			out = append(out, u)
		}
		cfg.TorBridgeSources = out
	}
	return nil
}

// aetherTorChainProfile returns the profile the engine should run for
// [p]: a copy with tor=chain when Settings.AetherTor arms Tor on top of
// the Aether tunnel. The stored profile is never mutated, and a profile
// that names its own Tor mode (or carries a hand-written command) keeps
// it — the toggle only fills the default. The Chain tab's Tor options
// ride along, exactly as the Psiphon toggle carries its own.
func aetherTorChainProfile(p *Profile, settings Settings) *Profile {
	if p == nil || p.Protocol != "aether" || !settings.AetherTor {
		return p
	}
	if strings.TrimSpace(p.Aether.Command) != "" {
		return p
	}
	if aetherEnumDefault(aetherTors, p.Aether.Tor, "off") != "off" {
		return p
	}
	cp := *p
	cp.Aether.Tor = "chain"
	cp.Aether.TorBridges = settings.ChainTorBridges
	cp.Aether.TorRelays = settings.ChainTorRelays
	cp.Aether.TorBridgeLines = settings.ChainTorBridgeLines
	return &cp
}

// aetherProfileTorChain reports whether the engine for [p] runs Tor on
// top of the tunnel (tor=chain): the app then dials the Tor listener,
// and connect must wait for a real circuit before the transport starts.
func aetherProfileTorChain(p *Profile) bool {
	return p != nil && p.Protocol == "aether" &&
		aetherEnumDefault(aetherTors, p.Aether.Tor, "off") == "chain"
}

// aetherTunnelOnlyProfile returns the profile the engine runs when the
// Tor hop is not its own business: a copy of [p] with tor turned off, so
// the arguments stop carrying --tor and --tor-bind, the tunnel takes
// back the port the app dials, and readiness is the tunnel's own budget
// again instead of a bootstrap's. What the hop needs — the bridge mode
// and the lines — stays on the copy for aetherTorHopSettings to read.
func aetherTunnelOnlyProfile(p *Profile) *Profile {
	if !aetherProfileTorChain(p) {
		return p
	}
	cp := *p
	cp.Aether.Tor = "off"
	return &cp
}

// aetherTorHopSettings returns the settings a standalone daemon carries
// the hop with. The Chain tab's Tor options are what a connect renders
// into the engine's arguments, whether the toggle armed the hop
// (aetherTorChainProfile copied them over) or the profile named its own
// mode and brought its own lines; reading them back out of [hop] hands
// the daemon exactly the bridges the engine run would have dialled
// instead of quietly switching to a different set.
func aetherTorHopSettings(settings Settings, hop *Profile) Settings {
	if hop == nil {
		return settings
	}
	cp := settings
	cp.ChainTorBridges = hop.Aether.TorBridges
	cp.ChainTorBridgeLines = hop.Aether.TorBridgeLines
	return cp
}

// normalizeChainPsiphon canonicalizes the Chain tab's Psiphon options
// the way normalizePsiphon does a profile's: mode to aether's enum,
// lists comma-separated, sets in built-in order, region upper-case —
// and rejects a country aether cannot read (a two-letter code or
// nothing). Called from SaveSettings, so a bad value never reaches a
// chain run.
func normalizeChainPsiphon(cfg *Settings) error {
	cfg.ChainPsiphonMode = aetherEnumDefault(aetherPsiphonModes, strings.TrimSpace(cfg.ChainPsiphonMode), "auto")
	cfg.ChainPsiphonCDN = joinComma(cfg.ChainPsiphonCDN)
	cfg.ChainPsiphonSNI = joinComma(cfg.ChainPsiphonSNI)
	cfg.ChainPsiphonSets = aetherCdnSetJoin(cfg.ChainPsiphonSets)
	cfg.ChainPsiphonRegion = strings.ToUpper(strings.TrimSpace(cfg.ChainPsiphonRegion))
	if cfg.ChainPsiphonRegion != "" && !validCountryCode(cfg.ChainPsiphonRegion) {
		return fmt.Errorf("chainPsiphonRegion must be a two-letter country code (e.g. DE) or empty")
	}
	return nil
}

// aetherPsiphonChainProfile returns the profile the engine should run
// for [p]: a copy with psiphon=chain when Settings.AetherPsiphon arms
// Psiphon on top of the Aether tunnel. The stored profile is never
// mutated, and a profile that names its own Psiphon mode (or carries a
// hand-written command) keeps it — the toggle only fills the default.
// The Chain tab's options ride along: they belong to the chain legs, and
// this leg runs Psiphon only because the chain toggle said so.
func aetherPsiphonChainProfile(p *Profile, settings Settings) *Profile {
	if p == nil || p.Protocol != "aether" || !settings.AetherPsiphon {
		return p
	}
	if strings.TrimSpace(p.Aether.Command) != "" {
		return p
	}
	if aetherEnumDefault(aetherPsiphons, p.Aether.Psiphon, "off") != "off" {
		return p
	}
	cp := *p
	cp.Aether.Psiphon = "chain"
	cp.Aether.PsiphonMode = settings.ChainPsiphonMode
	cp.Aether.PsiphonCDN = settings.ChainPsiphonCDN
	cp.Aether.PsiphonSNI = settings.ChainPsiphonSNI
	cp.Aether.PsiphonSets = settings.ChainPsiphonSets
	cp.Aether.PsiphonRegn = settings.ChainPsiphonRegion
	return &cp
}

// aetherProfilePsiphonChain reports whether the engine for [p] runs
// Psiphon on top of the tunnel (psiphon=chain): the app then dials the
// Psiphon listener, and connect must wait for a real tunnel before the
// transport starts.
func aetherProfilePsiphonChain(p *Profile) bool {
	return p != nil && p.Protocol == "aether" &&
		aetherEnumDefault(aetherPsiphons, p.Aether.Psiphon, "off") == "chain"
}

// aetherCoreOf returns the arguments the engine runs for [p] on [port]:
// the hand-written command when the profile carries one (its own
// listener stands, and when it names none the engine port is added),
// otherwise the settings on [port]. The log level is the engine's to
// add (AetherCore.of).
func aetherCoreOf(p *Profile, port int) (argv []string, listen int, custom bool) {
	if cmd := strings.TrimSpace(p.Aether.Command); cmd != "" {
		if args, _, ok := aetherCoreOfCommand(cmd); ok {
			listener := aetherListenerFlagOf(args)
			if containsStr(args, listener) {
				if l, okBy := aetherPortAfter(args, listener); okBy {
					return args, l, true
				}
			}
			// A command that named no listener gets a dialer on [port].
			fixed := aetherWithListener(args, listener, port)
			return fixed, port, true
		}
	}
	args := buildAetherArguments(p, port)
	// The dialer's listener: Psiphon's when it runs inside the tunnel,
	// Tor's when Tor does, the tunnel's own otherwise.
	listener := aetherListenerFlagOf(args)
	listen = port
	if l, okBy := aetherPortAfter(args, listener); okBy {
		listen = l
	}
	return args, listen, false
}

// --- profile normalization (AetherFmt.normalize) ---
//
// Every check runs in the order PattNG's normalize chain runs and
// returns the same rejection as an error; storage is only cleaned, so
// a value waiting out of use stays as written.

// normalizeAether cleans [p.Aether] in place and rejects what the core
// would not connect with. Called on SaveProfile, mirror of
// AetherFmt.normalize with the taken-port checks left out (NekoGo picks
// its engine port at connect time).
func normalizeAether(p *Profile) error {
	if p.Protocol != "aether" {
		return nil
	}
	cfg := &p.Aether
	if err := normalizeMasqueSNI(cfg); err != nil {
		return err
	}
	if err := normalizeFragment(cfg); err != nil {
		return err
	}
	if err := normalizeAetherEndpoints(p, cfg); err != nil {
		return err
	}
	if err := normalizeAetherDNS(cfg); err != nil {
		return err
	}
	if err := normalizeExitLoc(cfg); err != nil {
		return err
	}
	if err := normalizeECH(cfg); err != nil {
		return err
	}
	if err := normalizePsiphon(cfg); err != nil {
		return err
	}
	return normalizeTor(cfg)
}

// normalizeMasqueSNI: left out when it is the default, kept as written
// whatever the protocol; refused only while a MASQUE tunnel takes it.
func normalizeMasqueSNI(cfg *aetherSettings) error {
	name := strings.TrimSpace(cfg.MasqueSNI)
	inUse := aetherIsOverMasque(aetherProtocolDefault(cfg.Protocol)) &&
		cfg.Psiphon != "only" && cfg.Tor != "only"
	if name == "" {
		cfg.MasqueSNI = ""
		return nil
	}
	names, err := aetherMasqueSNINames(name)
	if inUse && err != nil {
		return err
	}
	if err != nil {
		// Kept as written while the field is out of use, same as before.
		return nil
	}
	// A single default name (the core's own www.cloudflare.com) means no
	// override at all; a list keeps every non-default name, and the core
	// receives --masque-sni name1,name2,...
	if len(names) == 1 && names[0] == aetherMasqueSNI {
		cfg.MasqueSNI = ""
		return nil
	}
	var kept []string
	for _, n := range names {
		if n == aetherMasqueSNI && len(names) == 1 {
			continue
		}
		kept = append(kept, n)
	}
	cfg.MasqueSNI = strings.Join(kept, ",")
	return nil
}

// normalizeFragment: only over MASQUE over HTTP/2 are the bounds checked.
func normalizeFragment(cfg *aetherSettings) error {
	inUse := aetherIsOverMasque(aetherProtocolDefault(cfg.Protocol)) &&
		aetherEnumDefault(aetherTransports, cfg.Transport, "h3") == "h2" &&
		cfg.Fragment
	sizeIn := strings.TrimSpace(cfg.FragmentSz)
	dlIn := strings.TrimSpace(cfg.FragmentDl)
	size, sizeOK := "", false
	if r, ok := aetherRangeParse(sizeIn, aetherFragmentSizeBounds); ok {
		size, sizeOK = r.String(), true
	}
	delay, delayOK := "", false
	if r, ok := aetherRangeParse(dlIn, aetherFragmentDelayBounds); ok {
		delay, delayOK = r.String(), true
	}
	if inUse {
		if sizeIn != "" && !sizeOK {
			return fmt.Errorf("fragment size %q is not a value aether takes (1-4096)", sizeIn)
		}
		if dlIn != "" && !delayOK {
			return fmt.Errorf("fragment delay %q is not a value aether takes (0-1000)", dlIn)
		}
	}
	cfg.FragmentSz = size
	cfg.FragmentDl = delay
	return nil
}

// normalizeAetherEndpoints: server + port for one-hop profiles, the
// outer/inner pair for two-hop ones (AetherFmt.normalizeEndpoints).
// aetherPortUnused reports whether the profile's own address and port
// reach nothing: a two-hop tunnel names its hops instead, and a
// carrier-only run dials no WARP endpoint at all. The editor hides the
// endpoint row for both, so save must not demand a port it never shows.
func aetherPortUnused(p Profile) bool {
	if p.Protocol != "aether" {
		return false
	}
	return aetherIsTwoHops(aetherEnumDefault(aetherProtocols, p.Aether.Protocol, "wg")) ||
		p.Aether.Psiphon == "only" || p.Aether.Tor == "only"
}

func normalizeAetherEndpoints(p *Profile, cfg *aetherSettings) error {
	protocol := aetherEnumDefault(aetherProtocols, cfg.Protocol, "wg")
	if aetherIsTwoHops(protocol) {
		outerText := strings.TrimSpace(cfg.WiwOuter)
		innerText := strings.TrimSpace(cfg.WiwInner)
		outer, okOuter := aetherEndpointParse(outerText)
		inner, okInner := aetherEndpointParse(innerText)
		if (outerText != "" && !okOuter) || (innerText != "" && !okInner) {
			return fmt.Errorf("endpoint missing or unreadable (host:port)")
		}
		if aetherNeedsDistinctHops(protocol) && okOuter && okInner && outer.host == inner.host {
			return fmt.Errorf("the two hops of a gool/mim tunnel must be different addresses")
		}
		cfg.WiwOuter = ""
		cfg.WiwInner = ""
		if okOuter {
			cfg.WiwOuter = aetherEndpointString(outer)
		}
		if okInner {
			cfg.WiwInner = aetherEndpointString(inner)
		}
		p.Address = ""
		p.Port = 0
		return nil
	}
	if trimmed := strings.TrimSpace(p.Address); trimmed != "" {
		ep, ok := aetherEndpointOf(trimmed, strconv.Itoa(p.Port))
		if !ok {
			return fmt.Errorf("peer endpoint %q is not an address:port", p.Address)
		}
		p.Address = ep.host
		p.Port = ep.port
	}
	cfg.WiwOuter, cfg.WiwInner = "", ""
	return nil
}

// normalizeAetherDNS: resolvers, each an address with or without a
// port, written back comma-separated (AetherFmt.normalizeDns).
func normalizeAetherDNS(cfg *aetherSettings) error {
	resolvers := splitCommaSpacer(cfg.DNS)
	for _, r := range resolvers {
		if _, ok := aetherEndpointParse(r); ok {
			continue
		}
		if _, ok := aetherEndpointOf(r, "53"); ok {
			continue
		}
		return fmt.Errorf("dns resolver %q is not an address aether dials", r)
	}
	cfg.DNS = strings.Join(resolvers, ",")
	return nil
}

// normalizeExitLoc: the exit rule as the core reads it, kept uppercase.
func normalizeExitLoc(cfg *aetherSettings) error {
	var sb strings.Builder
	for _, r := range cfg.ExitLoc {
		if !isSpaceRune(r) {
			sb.WriteRune(r)
		}
	}
	rule := strings.ToUpper(sb.String())
	if rule == "" {
		cfg.ExitLoc = ""
		return nil
	}
	if !aetherExitRule.MatchString(rule) {
		return fmt.Errorf("exit rule %q is not country codes aether reads (e.g. DE or DE,!NL)", rule)
	}
	cfg.ExitLoc = rule
	return nil
}

// normalizeECH: the resolver and the domain are left out when they are
// the defaults so the profile follows them, and refused only while ECH
// is in use over MASQUE with a WARP tunnel.
func normalizeECH(cfg *aetherSettings) error {
	dns := strings.TrimSpace(cfg.EchDNS)
	domain := strings.TrimSpace(cfg.EchDomain)
	inUse := cfg.Ech &&
		aetherIsOverMasque(aetherProtocolDefault(cfg.Protocol)) &&
		cfg.Psiphon != "only" && cfg.Tor != "only"
	if inUse && dns != "" && !aetherIsECHDNS(dns) {
		return fmt.Errorf("ech dns %q is not a resolver aether asks for the ECH key", dns)
	}
	if inUse && domain != "" && !aetherIsECHDomain(domain) {
		return fmt.Errorf("ech domain %q is not a domain aether asks the ECH record of", domain)
	}
	if dns == "" || dns == aetherECHDNS {
		dns = ""
	}
	if domain == "" || domain == aetherECHDomain {
		domain = ""
	}
	cfg.EchDNS, cfg.EchDomain = dns, domain
	return nil
}

// normalizePsiphon: mode cleaned, lists comma-separated, region upper.
func normalizePsiphon(cfg *aetherSettings) error {
	psiphon := aetherEnumDefault(aetherPsiphons, cfg.Psiphon, "off")
	if psiphon == "off" {
		cfg.Psiphon, cfg.PsiphonMode = "", ""
		cfg.PsiphonCDN, cfg.PsiphonSNI, cfg.PsiphonSets, cfg.PsiphonRegn = "", "", "", ""
		cfg.PsiphonBundledList = nil
		return nil
	}
	// Psiphon carries TCP alone and WARP's WireGuard endpoints answer
	// on UDP; the core refuses the pair. WireGuard over MASQUE goes,
	// as its WireGuard rides inside the MASQUE tunnel.
	if psiphon == "reverse" && !aetherIsOverMasque(aetherProtocolDefault(cfg.Protocol)) {
		return fmt.Errorf("psiphon reverse needs a MASQUE protocol: Psiphon carries TCP alone")
	}
	cfg.Psiphon = psiphon
	cfg.PsiphonMode = aetherEnumDefault(aetherPsiphonModes, cfg.PsiphonMode, "auto")
	cfg.PsiphonCDN = joinComma(cfg.PsiphonCDN)
	cfg.PsiphonSNI = joinComma(cfg.PsiphonSNI)
	cfg.PsiphonSets = aetherCdnSetJoin(cfg.PsiphonSets)
	cfg.PsiphonRegn = strings.ToUpper(strings.TrimSpace(cfg.PsiphonRegn))
	// Stored only when it says no; yes is the default.
	if cfg.PsiphonBundledList != nil && *cfg.PsiphonBundledList {
		cfg.PsiphonBundledList = nil
	}
	return nil
}

func joinComma(text string) string {
	parts := splitCommaSpacer(text)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ",")
}

// checkAetherShareable rejects aether profiles a link cannot carry
// round-trip: an endpoint-less one-hop profile. A hand-written command
// is not part of the link shape; the link exports the settings, which
// command carriers keep in sync through the editor anyway.
func checkAetherShareable(p *Profile) error {
	if p == nil {
		return fmt.Errorf("no profile")
	}
	protocol := aetherEnumDefault(aetherProtocols, p.Aether.Protocol, "wg")
	if aetherIsTwoHops(protocol) {
		if _, ok := aetherEndpointParse(p.Aether.WiwOuter); !ok {
			if _, ok := aetherEndpointParse(p.Aether.WiwInner); !ok {
				return fmt.Errorf("aether profile %q names no outer or inner hop", p.Name)
			}
		}
		return nil
	}
	if _, ok := aetherEndpointOf(p.Address, strconv.Itoa(p.Port)); !ok {
		return fmt.Errorf("aether profile %q has no readable endpoint (address:port)", p.Name)
	}
	return nil
}

// normalizeTor: bridges/relays cleaned, bridge lines one per line,
// Tor+Psiphon only nested (AetherFmt.normalizeTor).
func normalizeTor(cfg *aetherSettings) error {
	tor := aetherEnumDefault(aetherTors, cfg.Tor, "off")
	if tor == "off" {
		cfg.Tor, cfg.TorBridges, cfg.TorBridgeLines, cfg.TorRelays = "", "", "", ""
		return nil
	}
	if tor == "reverse" && !aetherIsOverMasque(aetherProtocolDefault(cfg.Protocol)) {
		return fmt.Errorf("tor reverse needs a MASQUE protocol: Tor carries TCP alone")
	}
	psiphon := aetherEnumDefault(aetherPsiphons, cfg.Psiphon, "off")
	// Tor and Psiphon go together only nested: two around it the core
	// refuses, two inside it or one alone leaves the app nothing to
	// dial the other on.
	nested := psiphon == "off" ||
		(tor == "chain" && psiphon == "reverse") ||
		(tor == "reverse" && psiphon == "chain")
	if !nested {
		return fmt.Errorf("tor and psiphon go together only nested (one inside the tunnel, the other around it)")
	}
	bridges := aetherEnumDefault(aetherTorBridges, cfg.TorBridges, "auto")
	lines := aetherBridgeLines(cfg.TorBridgeLines)
	if bridges == "own" && len(lines) == 0 {
		return fmt.Errorf("tor bridges 'own' needs at least one bridge line")
	}
	cfg.Tor = tor
	cfg.TorBridges = bridges
	cfg.TorBridgeLines = ""
	if bridges == "own" {
		cfg.TorBridgeLines = strings.Join(lines, "\n")
	}
	cfg.TorRelays = aetherEnumDefault(aetherTorRelays, cfg.TorRelays, "auto")
	return nil
}

// AetherCommandPreview renders the engine line a profile's settings
// produce, for the Aether tab's command box: the same shaping a connect
// applies, the hand-written command left out (the box compares against
// it), and the port a command that names no listener gets. The listen
// port a connect really uses is picked then, so this one is the
// placeholder the command reader would supply.
func (a *App) AetherCommandPreview(p Profile) string {
	if p.Protocol != "aether" || a.store == nil {
		return ""
	}
	settings := a.store.GetSettings()
	shaped := aetherTorChainProfile(aetherPsiphonChainProfile(&p, settings), settings)
	shaped.Aether.Command = ""
	args := buildAetherArguments(shaped, aetherDefaultCommandPort)
	args = append(args, "--log-level", aetherLogLevel(settings.LogLevel))
	return aetherCommandLine(args)
}

// aetherCommandLine writes argv as one line aetherWords reads back into
// the same words: a bridge line carries spaces, so it goes in quotes,
// and the quote chosen is the one the word does not contain.
func aetherCommandLine(argv []string) string {
	words := make([]string, 0, len(argv))
	for _, w := range argv {
		switch {
		case w == "":
			words = append(words, `""`)
		case !strings.ContainsFunc(w, isSpaceRune) && !strings.ContainsAny(w, `"'`):
			words = append(words, w)
		case !strings.Contains(w, `"`):
			words = append(words, `"`+w+`"`)
		case !strings.Contains(w, `'`):
			words = append(words, `'`+w+`'`)
		default:
			words = append(words, w)
		}
	}
	return strings.Join(words, " ")
}
