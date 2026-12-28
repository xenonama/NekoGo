package main

import (
	"fmt"
	"strings"
)

// usableSpoofHost returns the trimmed candidate when it can serve as a
// TLS server name / Host header: non-empty and not a loopback address.
func usableSpoofHost(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || isLoopbackAddress(v) {
		return ""
	}
	return v
}

// GenerateSpoofProfile creates and persists an SNI-spoofing copy of a
// normal eligible profile. The generated profile always points the
// transport at the local spoof engine (127.0.0.1:40443); the endpoint IP
// and decoy SNI are chosen at connect time from the SNI tab's lists, so
// they are never baked into the profile.
//
// The source profile is never modified.
func (a *App) GenerateSpoofProfile(sourceID, name string) (Profile, error) {
	src, ok := a.store.GetProfile(sourceID)
	if !ok {
		return Profile{}, fmt.Errorf("source profile %q not found", sourceID)
	}
	if src.Core.IsSpoof() {
		return Profile{}, fmt.Errorf("source profile %q is already a CoreSpoof (SNI spoofing) profile", src.Name)
	}
	if err := spoofEligibilityIssue(&src); err != nil {
		return Profile{}, fmt.Errorf("source profile %q is not eligible for SNI spoofing: %w", src.Name, err)
	}
	if strings.TrimSpace(src.RawOutbound) != "" {
		return Profile{}, fmt.Errorf("source profile %q has rawOutbound JSON; raw outbound profiles cannot be converted to SNI spoofing", src.Name)
	}
	// The loopback path in resolveSNITarget always dials remote port 443,
	// regardless of the stored Port. A non-loopback source uses its own
	// port, so anything other than 443 cannot be represented.
	if !isLocalPlaceholderAddress(src.Address) && src.Port != 443 {
		return Profile{}, fmt.Errorf("source profile %q uses port %d; a non-loopback source must use port 443 because SNI spoofing always dials remote port 443", src.Name, src.Port)
	}

	// Compute the real TLS server name and Host header BEFORE replacing
	// the address with the local placeholder, otherwise an IP address
	// would become the server_name.
	serverName := usableSpoofHost(src.ServerName)
	if serverName == "" {
		serverName = usableSpoofHost(src.Host)
	}
	if serverName == "" && isDomainAddress(src.Address) {
		serverName = usableSpoofHost(src.Address)
	}
	if serverName == "" {
		return Profile{}, fmt.Errorf("source profile %q has no usable server name: serverName, host and a domain address are all empty or loopback", src.Name)
	}
	host := usableSpoofHost(src.Host)
	if host == "" {
		host = serverName
	}

	copy := src
	copy.ID = ""
	copy.Name = strings.TrimSpace(name)
	if copy.Name == "" {
		copy.Name = src.Name + " (SNI Spoof)"
	}
	copy.Core = CoreSpoof
	copy.Address = "127.0.0.1"
	copy.Port = 40443
	copy.ServerName = serverName
	copy.Host = host

	// The Rust spoof engine injects its own ClientHello and relays the
	// transport itself, so Xray-only stream shaping copied from a decoy
	// source (dialMode/Decoy222, finalmask, TLS fragment) must be removed,
	// and promo "#..." suffixes on transport paths must be cut.
	copy = sanitizeSpoofProfile(copy)

	// A generated profile is standalone: it must not inherit a
	// subscription link or per-profile runtime measurements.
	copy.SubURL = ""
	copy.Group = ""
	copy.LastLatency = 0
	copy.LastTestedAt = nil
	copy.LastConnectedAt = ""
	copy.ConnectCount = 0
	copy.CountryCode = ""
	copy.CountryName = ""
	copy.CountryAt = nil

	// Duplicate check after sanitizing so two copies that would save to
	// the same effective configuration cannot both be generated.
	key := dedupeKey(&copy)
	for _, existing := range a.store.ListProfiles() {
		if !existing.Core.IsSpoof() {
			continue
		}
		if dedupeKey(&existing) == key {
			return Profile{}, fmt.Errorf("duplicate SNI spoofing profile: a CoreSpoof profile with the same settings already exists (%q)", existing.Name)
		}
	}

	// Use the same validation/persistence path as a normal profile save.
	return a.SaveProfile(copy)
}
