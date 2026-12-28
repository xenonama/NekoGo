package main

// sni_prebuilt.go — the complete pre-built IP/SNI lists bundled with
// NekoGo, copied verbatim from the sni-spoofing portable runtime
// (ip_list.txt / sni_list.txt). When the SNI tab lists are both empty
// and Auto-Scan is enabled, the auto scanner probes every entry here
// (no 32-entry checked-list cap) and appends every passing IP/SNI with
// the AutoAdded marker.
//
// Parsing mirrors sni spoofing/engine-ffi/src/seed.rs for the first
// usable IPv4 address (/32 = itself, /31 = network per RFC 3021, <= /30 =
// network + 1; bare IPs behave as /32) and expands each CIDR into up to
// sniPrebuiltIPsPerCIDR evenly-spaced usable addresses so a single
// throttled edge in a range does not sink the whole range. Comments/blank
// lines and invalid lines are skipped, and entries are deduped. Unlike the
// engine's first-launch seed, there is no 8-IP cap or 200-SNI cap here:
// the complete pre-built list is scanned.

import (
	_ "embed"
	"encoding/binary"
	"net"
	"strconv"
	"strings"
)

//go:embed sni_prebuilt_ip_list.txt
var sniPrebuiltIPListText string

//go:embed sni_prebuilt_sni_list.txt
var sniPrebuiltSNIListText string

var (
	embeddedPrebuiltIPs  = parseSNIPrebuiltIPList(sniPrebuiltIPListText)
	embeddedPrebuiltSNIs = parseSNIPrebuiltSNIList(sniPrebuiltSNIListText)
)

// Test hooks: a non-nil override replaces the embedded candidate lists
// so local-TLS tests can exercise the both-empty pre-built scan without
// dialing public Cloudflare addresses.
var (
	sniPrebuiltIPsOverride  []string
	sniPrebuiltSNIsOverride []string
)

// sniPrebuiltIPs returns a fresh copy of the complete pre-built endpoint
// list. Production expands the embedded 15 CIDRs into sampled addresses;
// tests may substitute a synthetic list.
func sniPrebuiltIPs() []string {
	if sniPrebuiltIPsOverride != nil {
		return cloneSlice(sniPrebuiltIPsOverride)
	}
	return cloneSlice(embeddedPrebuiltIPs)
}

// sniPrebuiltSNIs returns a fresh copy of the complete pre-built
// decoy-SNI list. Production always returns the embedded normalized
// list; tests may substitute a synthetic list.
func sniPrebuiltSNIs() []string {
	if sniPrebuiltSNIsOverride != nil {
		return cloneSlice(sniPrebuiltSNIsOverride)
	}
	return cloneSlice(embeddedPrebuiltSNIs)
}

// sniAutoScanListsEmpty reports the both-lists-empty precondition that
// switches Auto-Scan from the checked-entry flow to the complete
// pre-built list flow. A list with only unchecked entries is NOT empty
// and keeps the existing checked-entry behavior.
func sniAutoScanListsEmpty(s Settings) bool {
	return len(s.SNIIPs) == 0 && len(s.SNISNIs) == 0
}

// sniAutoScanPrebuiltPending is the single precondition for the
// both-lists-empty flow: Auto-Scan is on and both lists are empty.
func sniAutoScanPrebuiltPending(s Settings) bool {
	return s.SNIAutoScanOnConnect && sniAutoScanListsEmpty(s)
}

// sniPrebuiltIPsPerCIDR bounds how many usable addresses each embedded
// CIDR expands into. Six samples per official Cloudflare range turn the
// 15-line pre-built file into a 90-address scan pool without materialising
// multi-million-address blocks.
const sniPrebuiltIPsPerCIDR = 6

// prebuiltIPsForBlock returns up to maxPerBlock usable host addresses in
// network/prefix, always starting with the first usable address (RFC 3021
// for /31, the host itself for /32) and spreading the rest evenly through
// the usable span so a throttled sub-prefix does not hide the others.
func prebuiltIPsForBlock(network uint32, prefix, maxPerBlock int) []uint32 {
	if maxPerBlock < 1 {
		maxPerBlock = 1
	}
	switch prefix {
	case 32:
		return []uint32{network}
	case 31:
		if maxPerBlock == 1 {
			return []uint32{network}
		}
		return []uint32{network, network + 1}
	}
	size := uint64(1) << uint(32-prefix)
	usable := size - 2
	if usable == 0 {
		return nil
	}
	first := uint64(network) + 1
	n := uint64(maxPerBlock)
	if n > usable {
		n = usable
	}
	if n == 1 {
		return []uint32{uint32(first)}
	}
	lastIdx := usable - 1
	out := make([]uint32, 0, n)
	for i := uint64(0); i < n; i++ {
		idx := i * lastIdx / (n - 1)
		out = append(out, uint32(first+idx))
	}
	return out
}

// parseSNIPrebuiltIPList parses one CIDR (or bare IPv4 address) per line
// into sampled usable addresses of each block, in file order, deduped.
// There is deliberately no entry cap: this feeds the complete pre-built
// list scan.
func parseSNIPrebuiltIPList(text string) []string {
	out := make([]string, 0)
	seen := make(map[string]bool)
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ipPart := line
		prefix := 32
		if ip, pfx, ok := strings.Cut(line, "/"); ok {
			ipPart = strings.TrimSpace(ip)
			p, err := strconv.Atoi(strings.TrimSpace(pfx))
			if err != nil || p < 0 || p > 32 {
				continue
			}
			prefix = p
		}
		addr := net.ParseIP(ipPart).To4()
		if addr == nil {
			continue
		}
		v := binary.BigEndian.Uint32(addr)
		mask := uint32(0)
		if prefix > 0 {
			mask = ^uint32(0) << uint(32-prefix)
		}
		network := v & mask
		for _, host := range prebuiltIPsForBlock(network, prefix, sniPrebuiltIPsPerCIDR) {
			ip := net.IPv4(byte(host>>24), byte(host>>16), byte(host>>8), byte(host)).String()
			if ip == "" || seen[ip] {
				continue
			}
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}

// parseSNIPrebuiltSNIList parses one hostname per line: trimmed, lowercased,
// trailing dots stripped, deduped, in file order. No entry cap.
func parseSNIPrebuiltSNIList(text string) []string {
	out := make([]string, 0)
	seen := make(map[string]bool)
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		norm := strings.ToLower(line)
		norm = strings.TrimRight(norm, ".")
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}
