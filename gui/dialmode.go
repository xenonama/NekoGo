package main

// Decoy222 / dialMode support follows PattN by Patterniha
// (https://github.com/patterniha/PattN) and Patterniha's Xray-core fork
// (https://github.com/patterniha/Xray-core, branch decoy222), whose
// transport/internet/dialmode.go defines the option grammar and validation
// rules mirrored below. NekoGo keeps the raw dialMode string verbatim:
// the fork parses it case-sensitively and without trimming.

import (
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// DialModePresets are the PattN profile-editor presets, in PattN order.
// The values are written verbatim into the Xray streamSettings.sockopt
// dialMode field. The last one is Patterniha's Decoy222 mode.
var DialModePresets = []string{
	"oob.0",
	"oob.0,0",
	"ttl.10",
	"Decoy222.auto.chatgpt.com",
}

// normalizeTransportPath strips the Telegram/channel promo fragment that
// Iranian config feeds append to a ws/xhttp/httpupgrade path (for example
// "/l33t#TELEGRAM--...?ed=2560"). Xray's WebSocket dialer builds a URL from
// the path string, so a "#" silently truncates the request target there;
// sing-box treats "#" as part of the path and sends it escaped, which makes
// the same profile fail on sing-box. Cutting at the first "#" reproduces
// the path every real server accepts (the text before the promo marker).
// A query that is genuinely part of the path before the "#" is preserved.
func normalizeTransportPath(network, path string) string {
	switch strings.ToLower(strings.TrimSpace(network)) {
	case "ws", "httpupgrade", "xhttp", "http":
	default:
		return path
	}
	s := strings.TrimSpace(path)
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	if s == "" && strings.TrimSpace(path) != "" {
		return "/"
	}
	return s
}

// sanitizeSpoofProfile clears stream-shaping fields that belong to the Xray
// Decoy222/TLS-fragment layer and would otherwise leak onto a CoreSpoof
// copy generated from a normal decoy profile. The spoof engine performs its
// own fake ClientHello injection; a nested dialMode/finalmask/fragment
// would either be ignored or split the ClientHello the engine needs whole.
func sanitizeSpoofProfile(p Profile) Profile {
	p.DialMode = ""
	p.FinalMask = ""
	p.TLSFragment = ""
	p.TLSFragmentLen = ""
	p.TLSFragmentInt = 0
	p.Path = normalizeTransportPath(p.Network, p.Path)
	return p
}

// validateDialMode mirrors parseDialMode/decoy.Parse from Patterniha's
// Xray-core (transport/internet/dialmode.go and decoy/decoy.go). It rejects
// exactly what the fork rejects: unknown options, duplicates, family
// conflicts, out-of-range oob/ttl values, Decoy222 combined with oob/ttl,
// malformed Decoy222 specs, and whitespace/newlines. It deliberately does
// not trim or lowercase the value, because the fork matches it verbatim.
func validateDialMode(p *Profile) error {
	if p == nil || p.DialMode == "" {
		return nil
	}
	dialMode := p.DialMode
	if strings.ContainsAny(dialMode, " \t\r\n") {
		return fmt.Errorf("dialMode %q: whitespace is not allowed", dialMode)
	}
	seen := map[string]bool{}
	decoySeen := false
	for _, entry := range strings.Split(dialMode, ";") {
		if entry == "" {
			return fmt.Errorf("invalid dialMode: %q", dialMode)
		}
		if spec, ok := strings.CutPrefix(entry, "Decoy222."); ok {
			if decoySeen || !validDecoy222Spec(spec) {
				return fmt.Errorf(`invalid dialMode %q, want "Decoy222.[strict.][transmitfile.][hello|swap|hex|get|post|embed.][1..255|ipopt|md5.]<name or hex>" once`, dialMode)
			}
			decoySeen = true
			continue
		}
		name, family, list, ok := splitDialModeOption(entry)
		if !ok {
			return fmt.Errorf("unsupported dialMode %q", dialMode)
		}
		key := name + family
		if seen[key] {
			return fmt.Errorf("duplicate %s option in dialMode %q", key, dialMode)
		}
		seen[key] = true
		minValue := 0
		if name == "ttl" {
			minValue = 1
		}
		if list == "" {
			return fmt.Errorf("invalid dialMode: %q", dialMode)
		}
		for _, part := range strings.Split(list, ",") {
			if part == "_" {
				continue
			}
			n, err := strconv.Atoi(part)
			if err != nil || n < minValue || n > 255 {
				return fmt.Errorf("invalid dialMode: %q", dialMode)
			}
		}
	}
	for _, name := range []string{"oob", "ttl"} {
		if seen[name] && (seen[name+"4"] || seen[name+"6"]) {
			return fmt.Errorf(`dialMode: "%s" can't be combined with "%s4"/"%s6": %q`, name, name, name, dialMode)
		}
	}
	if decoySeen && len(seen) > 0 {
		return fmt.Errorf(`dialMode: "Decoy222" can't be combined with "oob" or "ttl": %q`, dialMode)
	}
	return nil
}

func splitDialModeOption(entry string) (name, family, list string, ok bool) {
	head, list, found := strings.Cut(entry, ".")
	if !found {
		return "", "", "", false
	}
	for _, n := range []string{"oob", "ttl"} {
		switch head {
		case n:
			return n, "", list, true
		case n + "4":
			return n, "4", list, true
		case n + "6":
			return n, "6", list, true
		}
	}
	return "", "", "", false
}

// validDecoy222Spec mirrors decoy.Parse from Patterniha's Xray-core.
func validDecoy222Spec(spec string) bool {
	word, rest, _ := strings.Cut(spec, ".")
	if word == "strict" {
		word, rest, _ = strings.Cut(rest, ".")
	}
	if word == "transmitfile" && strings.Contains(rest, ".") {
		word, rest, _ = strings.Cut(rest, ".")
	}
	if (word == "hellostart" || word == "hostname") && strings.Contains(rest, ".") {
		return false
	}
	method := ""
	switch word {
	case "hello", "clienthello", "swap", "fullhello", "get", "post", "embed":
		if strings.Contains(rest, ".") {
			method = word
			word, rest, _ = strings.Cut(rest, ".")
		}
	case "hex":
		method = word
		word, rest, _ = strings.Cut(rest, ".")
	}
	name := word
	explicitDrop := false
	dropKind := ""
	if rest != "" {
		name = word + "." + rest
		if word == "auto-ipopt" {
			return false
		}
		if kind, ok := decoyDropKind(word); ok {
			dropKind = kind
			name = rest
			explicitDrop = true
		} else if n, err := strconv.Atoi(word); err == nil {
			// parseDrop accepts any Atoi word, then rejects an
			// out-of-range or non-canonical TTL (0, 256, 010).
			if n < 1 || n > 255 || strconv.Itoa(n) != word {
				return false
			}
			dropKind = "ttl"
			name = rest
			explicitDrop = true
		}
	}
	if method == "embed" && dropKind != "" && dropKind != "auto" && dropKind != "ttl" {
		return false
	}
	if method == "hex" {
		raw, err := hex.DecodeString(strings.TrimPrefix(name, "0x"))
		return err == nil && len(raw) > 5
	}
	if !validDecoyName(name) || (!explicitDrop && !strings.Contains(name, ".")) {
		return false
	}
	return true
}

func decoyDropKind(word string) (string, bool) {
	switch word {
	case "auto", "ipopt", "md5":
		return word, true
	}
	return "", false
}

func validDecoyName(name string) bool {
	if name == "" || len(name) > 253 || net.ParseIP(name) != nil {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
	}
	for _, c := range []byte(name) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// dialModeHasDecoy222 reports whether the profile uses Signed/Decoy222
// dialing. Used for validation warnings (fragment incompatibility) and
// UI/debug decisions.
func dialModeHasDecoy222(dialMode string) bool {
	return strings.Contains(strings.ToLower(dialMode), "decoy222")
}
