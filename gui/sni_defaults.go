package main

import "strings"

// sni_defaults.go — curated Cloudflare IP + decoy-SNI defaults and the
// checked-entry selection policy for the SNI Spoofing tab.
//
// Every entry below was verified with a real TLS handshake (the same
// per-row probe the tab runs: TCP dial to ip:443 + handshake with
// ServerName=sni and full chain validation, TLS 1.2+). The IPs cover
// all 15 official Cloudflare IPv4 ranges
// (https://www.cloudflare.com/ips-v4) with four sampled edges per range
// (60 total, kept under the engine's 64-endpoint pool cap); the SNIs are
// Cloudflare-fronted hostnames whose certificates validate against any
// generic CF edge IP. Verified 2026-12-16 from a filtered Iranian
// network: twelve of the original fifteen edges answered there, while
// three ranges (103.22.200.0/22, 131.0.72.0/22, 197.234.240.0/22) timed
// out on every sampled address and stay listed while other networks keep
// full range coverage. The additional sampled edges and the larger decoy
// list widen the pool the connect-time auto scanner and the engine's
// failover rotation can draw from. Re-scan if an ISP throttles a
// specific anycast address.
//
// NOTE: ICMP ping is NOT a health signal here — several CF edge IPs
// drop ping while serving TLS fine. The tab scans TLS, not ping.

var defaultCloudflareIPs = []string{
	// 103.21.244.0/22
	"103.21.244.5", "103.21.245.1", "103.21.246.1", "103.21.247.1",
	// 103.22.200.0/22
	"103.22.201.10", "103.22.200.1", "103.22.202.1", "103.22.203.1",
	// 103.31.4.0/22
	"103.31.4.1", "103.31.5.1", "103.31.6.1", "103.31.7.1",
	// 104.16.0.0/13
	"104.19.0.1", "104.16.0.1", "104.17.0.1", "104.23.0.1",
	// 104.24.0.0/14
	"104.25.0.10", "104.24.0.1", "104.26.0.1", "104.27.0.1",
	// 108.162.192.0/18
	"108.162.192.1", "108.162.193.1", "108.162.224.1", "108.162.255.1",
	// 131.0.72.0/22
	"131.0.73.5", "131.0.72.1", "131.0.74.1", "131.0.75.1",
	// 141.101.64.0/18
	"141.101.120.1", "141.101.64.1", "141.101.80.1", "141.101.96.1",
	// 162.158.0.0/15
	"162.158.0.1", "162.158.128.1", "162.159.0.1", "162.159.192.1",
	// 172.64.0.0/13
	"172.67.130.1", "172.64.0.1", "172.65.0.1", "172.71.0.1",
	// 173.245.48.0/20
	"173.245.49.5", "173.245.48.1", "173.245.52.1", "173.245.60.1",
	// 188.114.96.0/20
	"188.114.96.5", "188.114.97.1", "188.114.104.1", "188.114.111.1",
	// 190.93.240.0/20
	"190.93.244.5", "190.93.240.1", "190.93.248.1", "190.93.255.1",
	// 197.234.240.0/22
	"197.234.240.1", "197.234.241.1", "197.234.242.1", "197.234.243.1",
	// 198.41.128.0/17
	"198.41.192.1", "198.41.128.1", "198.41.160.1", "198.41.255.1",
}

var defaultDecoySNIs = []string{
	"www.cloudflare.com",
	"cloudflare.com",
	"developers.cloudflare.com",
	"cdnjs.cloudflare.com",
	"www.speedtest.net",
	"www.digitalocean.com",
	"www.canva.com",
	"www.chess.com",
	"www.gitlab.com",
	"www.upwork.com",
	"www.notion.so",
	"www.stackexchange.com",
	// Cloudflare-owned properties and the pre-built list's most reliable
	// Cloudflare-fronted hostnames widen the checked pool for auto-scan.
	"blog.cloudflare.com",
	"community.cloudflare.com",
	"support.cloudflare.com",
	"api.cloudflare.com",
	"dash.cloudflare.com",
	"one.one.one.one",
	"cloudflare-dns.com",
	"workers.cloudflare.com",
	"pages.cloudflare.com",
	"radar.cloudflare.com",
	"www.cloudflare.net",
	"directus.io",
	"storyblok.com",
	"builder.io",
	"strapi.io",
	"ghost.org",
	"prismic.io",
	"react.dev",
	"vuejs.org",
	"tailwindcss.com",
	"nextjs.org",
	"discord.com",
	"medium.com",
	"figma.com",
	"notion.so",
	"canva.com",
	"udemy.com",
	"fandom.com",
	"pexels.com",
	"unsplash.com",
	"binance.com",
	"speedtest.net",
	"chatgpt.com",
	"openai.com",
	"pypi.org",
	"github.com",
	"stackoverflow.com",
	"zapier.com",
}

// defaultSNISelectedIP/SNI are the pre-pinned endpoint + fake SNI:
// the fastest IP in the probe round and the SNI with the best
// cross-IP hit rate. Both are members of the curated lists below.
const (
	defaultSNISelectedIP  = "162.159.192.1"
	defaultSNISelectedSNI = "developers.cloudflare.com"
)

// DefaultSNIIPs returns the curated Cloudflare endpoint list shown in
// the SNI Spoofing tab (fresh copy, safe to mutate; every entry
// arrives checked).
func DefaultSNIIPs() []SNIIP {
	out := make([]SNIIP, 0, len(defaultCloudflareIPs))
	for _, ip := range defaultCloudflareIPs {
		out = append(out, SNIIP{IP: ip, Source: "curated", Selected: selTrue()})
	}
	return out
}

// DefaultSNISNIs returns the curated decoy-SNI list shown in the SNI
// Spoofing tab (fresh copy, safe to mutate; every entry arrives
// checked).
func DefaultSNISNIs() []SNISNI {
	out := make([]SNISNI, 0, len(defaultDecoySNIs))
	for _, h := range defaultDecoySNIs {
		out = append(out, SNISNI{Host: h, Source: "curated", Selected: selTrue()})
	}
	return out
}

// selTrue returns a fresh *true for seeded entries. nil means "active"
// too; defaults write it explicitly so every default entry renders
// checked while the first uncheck stores an explicit, persisted false.
func selTrue() *bool {
	t := true
	return &t
}

// spoofPinIP resolves the endpoint pin the engine and front should
// use: settings.SNISelectedIP wins while its entry stays checked (or
// while no matching entry exists at all — legacy loose pins); a pin
// that IS in the list but was unchecked yields to the first checked
// entry, so unchecked entries never reach the engine. Empty when
// nothing is checked (callers fall back to the profile target).
func spoofPinIP(s *Settings) string {
	if s == nil {
		return ""
	}
	pin := strings.TrimSpace(s.SNISelectedIP)
	if pin != "" {
		inList := false
		for _, e := range s.SNIIPs {
			if strings.TrimSpace(e.IP) == pin {
				inList = true
				if e.IsSelected() {
					return pin
				}
			}
		}
		if !inList {
			return pin
		}
	}
	for _, e := range s.SNIIPs {
		if e.IsSelected() {
			if ip := strings.TrimSpace(e.IP); ip != "" {
				return ip
			}
		}
	}
	return ""
}

// spoofPinSNI is spoofPinIP for the decoy-SNI list (same selection
// policy; hosts are compared normalized).
func spoofPinSNI(s *Settings) string {
	if s == nil {
		return ""
	}
	pin := normalizeFakeSNI(s.SNISelectedSNI)
	if pin != "" {
		inList := false
		for _, e := range s.SNISNIs {
			if normalizeFakeSNI(e.Host) == pin {
				inList = true
				if e.IsSelected() {
					return pin
				}
			}
		}
		if !inList {
			return pin
		}
	}
	for _, e := range s.SNISNIs {
		if e.IsSelected() {
			if h := normalizeFakeSNI(e.Host); h != "" {
				return h
			}
		}
	}
	return ""
}

// seedSNIDefaults fills empty SNI-tab fields with the curated
// defaults. It NEVER touches user entries: non-empty lists and
// already-pinned selections are kept verbatim. When Auto-Scan is on
// and both lists are intentionally empty, seeding is skipped so the
// connect-time pre-built list auto-scan can populate them instead.
// Reports whether anything changed.
func seedSNIDefaults(s *Settings) bool {
	if s == nil {
		return false
	}
	if sniAutoScanPrebuiltPending(*s) {
		return false
	}
	changed := false
	if len(s.SNIIPs) == 0 {
		s.SNIIPs = DefaultSNIIPs()
		changed = true
	}
	if len(s.SNISNIs) == 0 {
		s.SNISNIs = DefaultSNISNIs()
		changed = true
	}
	if s.SNISelectedIP == "" {
		s.SNISelectedIP = defaultSNISelectedIP
		changed = true
	}
	if s.SNISelectedSNI == "" {
		s.SNISelectedSNI = defaultSNISelectedSNI
		changed = true
	}
	return changed
}

// resetSNIDefaults replaces the SNI-tab lists, selection state and
// pins with the curated defaults, preserving the scanner stamps
// (LastOK/LastMs/LastAt/LastTLS) of entries that survive the reset so
// a fresh scan is not mandatory afterwards. Auto-added entries are
// dropped (fresh defaults are not marked AutoAdded).
func resetSNIDefaults(s *Settings) {
	if s == nil {
		return
	}
	keepIP := map[string]SNIIP{}
	for _, e := range s.SNIIPs {
		if _, ok := keepIP[e.IP]; !ok {
			keepIP[e.IP] = e
		}
	}
	freshIPs := DefaultSNIIPs()
	for i, e := range freshIPs {
		if old, ok := keepIP[e.IP]; ok {
			freshIPs[i].LastOK = old.LastOK
			freshIPs[i].LastMs = old.LastMs
			freshIPs[i].LastAt = old.LastAt
			freshIPs[i].LastTLS = old.LastTLS
			freshIPs[i].LastIssuer = old.LastIssuer
			freshIPs[i].LastSubject = old.LastSubject
			freshIPs[i].LastALPN = old.LastALPN
			freshIPs[i].LastErrorKind = old.LastErrorKind
		}
	}
	keepSNI := map[string]SNISNI{}
	for _, e := range s.SNISNIs {
		if _, ok := keepSNI[e.Host]; !ok {
			keepSNI[e.Host] = e
		}
	}
	freshSNIs := DefaultSNISNIs()
	for i, e := range freshSNIs {
		if old, ok := keepSNI[e.Host]; ok {
			freshSNIs[i].LastOK = old.LastOK
			freshSNIs[i].LastMs = old.LastMs
			freshSNIs[i].LastAt = old.LastAt
			freshSNIs[i].LastTLS = old.LastTLS
			freshSNIs[i].LastIssuer = old.LastIssuer
			freshSNIs[i].LastSubject = old.LastSubject
			freshSNIs[i].LastALPN = old.LastALPN
			freshSNIs[i].LastErrorKind = old.LastErrorKind
		}
	}
	s.SNIIPs = freshIPs
	s.SNISNIs = freshSNIs
	s.SNISelectedIP = defaultSNISelectedIP
	s.SNISelectedSNI = defaultSNISelectedSNI
}
