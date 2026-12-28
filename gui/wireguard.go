package main

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Native WireGuard profile support.
//
// The endpoint lives in Profile.Address/Profile.Port (so endpoint
// pickers and the shared scanner work unchanged); the tunnel keys and
// interface knobs live in the typed WireGuard fields on Profile. Each
// core builder maps those fields to its own WireGuard schema:
//
//   sing-box endpoint: type=wireguard, address (local CIDRs), private_key,
//     mtu, peers[{address, port, public_key, allowed_ips,
//     persistent_keepalive_interval, reserved}] (sing-box 1.13+ removed
//     the legacy wireguard outbound schema)
//   Xray outbound: protocol=wireguard, settings.secretKey, settings.address,
//     settings.peers[{publicKey, endpoint, keepAlive, allowedIPs}],
//     settings.mtu, settings.reserved
//   mihomo proxy: type=wireguard, server, port, ip, private-key,
//     public-key, reserved, mtu, persistent-keepalive, udp
//
// Raw WireGuard profiles keep working byte-for-byte: every builder still
// gives RawOutbound precedence over the native mapping.

const (
	wgDefaultLocalAddress = "172.16.0.2/32"
	wgDefaultMTU          = 1420
	wgDefaultKeepalive    = 25
)

// wireGuardConfig is the validated, defaulted form of a native
// WireGuard profile used by the three core builders.
type wireGuardConfig struct {
	PrivateKey    string
	PeerPublicKey string
	Addresses     []string
	MTU           int
	Reserved      []int
	Keepalive     int
}

func isWireGuardProfile(p *Profile) bool {
	return p != nil && p.Protocol == "wireguard" && strings.TrimSpace(p.RawOutbound) == ""
}

// decodeWireGuardKey decodes a standard base64 WireGuard key (32 bytes).
// Unpadded base64 is accepted too because some generators omit padding.
func decodeWireGuardKey(label, raw string) ([]byte, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return nil, fmt.Errorf("%s is required", label)
	}
	b, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(key)
	}
	if err != nil {
		return nil, fmt.Errorf("%s is not valid base64: %w", label, err)
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("%s must decode to 32 bytes (got %d)", label, len(b))
	}
	return b, nil
}

// parseWireGuardAddresses validates and canonicalizes the local address
// list. A bare IP gets /32 (IPv4) or /128 (IPv6); comma/newline separated
// lists are accepted (e.g. "172.16.0.2/32, fd01::2/128").
func parseWireGuardAddresses(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{wgDefaultLocalAddress}, nil
	}
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(part); err == nil {
			if prefix.Addr().Is4() && prefix.Bits() > 32 || prefix.Addr().Is6() && prefix.Bits() > 128 {
				return nil, fmt.Errorf("wireGuardAddress has an invalid prefix length: %q", part)
			}
			out = append(out, prefix.String())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("wireGuardAddress %q is not an IP or CIDR", part)
		}
		if addr.Is4() {
			out = append(out, addr.String()+"/32")
		} else {
			out = append(out, addr.String()+"/128")
		}
	}
	if len(out) == 0 {
		return []string{wgDefaultLocalAddress}, nil
	}
	return out, nil
}

// parseWireGuardReserved parses the optional 3-byte WARP reserved field.
// Empty means "not set". Accepts "0,0,0", "0 0 0" or "[0,0,0]".
func parseWireGuardReserved(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	raw = strings.Trim(raw, "[]")
	raw = strings.ReplaceAll(raw, " ", ",")
	parts := strings.Split(raw, ",")
	var out []int
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return nil, fmt.Errorf("wireGuardReserved must be three bytes 0..255 (e.g. 0,0,0), got %q", raw)
		}
		out = append(out, n)
	}
	if len(out) != 3 {
		return nil, fmt.Errorf("wireGuardReserved must have exactly three bytes (e.g. 0,0,0), got %d", len(out))
	}
	return out, nil
}

// validateWireGuardProfile validates and normalizes the typed WireGuard
// fields. It is called with a pointer so defaults can be filled in on
// save/import, while validation errors still block bad input early.
func validateWireGuardProfile(p *Profile) error {
	if p == nil {
		return fmt.Errorf("nil profile")
	}
	if _, err := decodeWireGuardKey("wireGuardPrivateKey", p.WireGuardPrivateKey); err != nil {
		return fmt.Errorf("%w (or supply rawOutbound JSON)", err)
	}
	if _, err := decodeWireGuardKey("wireGuardPeerPublicKey", p.WireGuardPeerPublicKey); err != nil {
		return fmt.Errorf("%w (or supply rawOutbound JSON)", err)
	}
	addresses, err := parseWireGuardAddresses(p.WireGuardAddress)
	if err != nil {
		return err
	}
	if p.WireGuardAddress == "" {
		p.WireGuardAddress = strings.Join(addresses, ", ")
	}
	if _, err := parseWireGuardReserved(p.WireGuardReserved); err != nil {
		return err
	}
	if p.WireGuardMTU == 0 {
		p.WireGuardMTU = wgDefaultMTU
	}
	if p.WireGuardMTU < 576 || p.WireGuardMTU > 65535 {
		return fmt.Errorf("wireGuardMtu must be 576..65535 (got %d)", p.WireGuardMTU)
	}
	if p.WireGuardKeepalive < 0 || p.WireGuardKeepalive > 65535 {
		return fmt.Errorf("wireGuardKeepalive must be 0..65535 seconds (got %d)", p.WireGuardKeepalive)
	}
	if p.WireGuardKeepalive == 0 {
		p.WireGuardKeepalive = wgDefaultKeepalive
	}
	return nil
}

// effectiveWireGuard resolves defaults and parses a native WireGuard
// profile for the core builders.
func effectiveWireGuard(p *Profile) (wireGuardConfig, error) {
	if p == nil {
		return wireGuardConfig{}, fmt.Errorf("nil profile")
	}
	if _, err := decodeWireGuardKey("wireGuardPrivateKey", p.WireGuardPrivateKey); err != nil {
		return wireGuardConfig{}, fmt.Errorf("%w (or supply rawOutbound JSON)", err)
	}
	if _, err := decodeWireGuardKey("wireGuardPeerPublicKey", p.WireGuardPeerPublicKey); err != nil {
		return wireGuardConfig{}, fmt.Errorf("%w (or supply rawOutbound JSON)", err)
	}
	addresses, err := parseWireGuardAddresses(p.WireGuardAddress)
	if err != nil {
		return wireGuardConfig{}, err
	}
	reserved, err := parseWireGuardReserved(p.WireGuardReserved)
	if err != nil {
		return wireGuardConfig{}, err
	}
	mtu := p.WireGuardMTU
	if mtu == 0 {
		mtu = wgDefaultMTU
	}
	if mtu < 576 || mtu > 65535 {
		return wireGuardConfig{}, fmt.Errorf("wireGuardMtu must be 576..65535 (got %d)", mtu)
	}
	keepalive := p.WireGuardKeepalive
	if keepalive == 0 {
		keepalive = wgDefaultKeepalive
	}
	if keepalive < 0 || keepalive > 65535 {
		return wireGuardConfig{}, fmt.Errorf("wireGuardKeepalive must be 0..65535 seconds (got %d)", keepalive)
	}
	if strings.TrimSpace(p.Address) == "" {
		return wireGuardConfig{}, fmt.Errorf("wireguard needs a server address")
	}
	if p.Port < 1 || p.Port > 65535 {
		return wireGuardConfig{}, fmt.Errorf("wireguard needs a server port 1..65535 (got %d)", p.Port)
	}
	return wireGuardConfig{
		PrivateKey:    strings.TrimSpace(p.WireGuardPrivateKey),
		PeerPublicKey: strings.TrimSpace(p.WireGuardPeerPublicKey),
		Addresses:     addresses,
		MTU:           mtu,
		Reserved:      reserved,
		Keepalive:     keepalive,
	}, nil
}

// wireGuardEndpoint renders the peer endpoint safely for IPv4 and IPv6.
func wireGuardEndpoint(address string, port int) string {
	return net.JoinHostPort(strings.Trim(address, "[]"), strconv.Itoa(port))
}

// singBoxWireGuardEndpoint maps a native WireGuard profile to the sing-box
// endpoint schema. Current sing-box (1.13+) and nekogo_core both reject the
// legacy outbound fields (local_address, peer_public_key, ...), so the
// profile must render as a top-level endpoint; its tag still routes like
// an outbound ("proxy").
func singBoxWireGuardEndpoint(p *Profile) (map[string]any, error) {
	wg, err := effectiveWireGuard(p)
	if err != nil {
		return nil, err
	}
	peer := map[string]any{
		"address":     strings.Trim(strings.TrimSpace(p.Address), "[]"),
		"port":        p.Port,
		"public_key":  wg.PeerPublicKey,
		"allowed_ips": []string{"0.0.0.0/0", "::/0"},
	}
	if wg.Keepalive > 0 {
		peer["persistent_keepalive_interval"] = wg.Keepalive
	}
	if len(wg.Reserved) > 0 {
		peer["reserved"] = wg.Reserved
	}
	return map[string]any{
		"type":        "wireguard",
		"tag":         "proxy",
		"address":     wg.Addresses,
		"private_key": wg.PrivateKey,
		"mtu":         wg.MTU,
		"peers":       []any{peer},
	}, nil
}
