package main

import (
	"encoding/base64"
	"log"
	"runtime"
	"strings"
)

// Feature 39: secrets at rest. Profile credentials (UUID/password), their
// subscription source URL and the feed URLs in Settings are wrapped with
// Windows DPAPI before config.json is written and unwrapped transparently on
// load. Out-of-band values carry the "dpapi1:" prefix, so older plaintext
// files keep loading and are migrated on the next save.

const secretDPAPIPrefix = "dpapi1:"

// Test seam: tests on Windows use the real DPAPI; other platforms can plug a
// deterministic stub (or Windows tests can stub it) to exercise the round trip.
var (
	secretProtectHook   func([]byte) ([]byte, error)
	secretUnprotectHook func([]byte) ([]byte, error)
)

func secretProtect(b []byte) ([]byte, error) {
	if secretProtectHook != nil {
		return secretProtectHook(b)
	}
	return dpapiCall(true, b, nil)
}

func secretUnprotect(b []byte) ([]byte, error) {
	if secretUnprotectHook != nil {
		return secretUnprotectHook(b)
	}
	return dpapiCall(false, b, nil)
}

func secretEncryptionAvailable() bool {
	return runtime.GOOS == "windows" || secretProtectHook != nil
}

func sealSecret(value string) string {
	if value == "" || strings.HasPrefix(value, secretDPAPIPrefix) {
		return value
	}
	if !secretEncryptionAvailable() {
		return value
	}
	out, err := secretProtect([]byte(value))
	if err != nil {
		log.Printf("[config] WARNING: could not DPAPI-encrypt a secret at rest: %v", err)
		return value
	}
	return secretDPAPIPrefix + base64.StdEncoding.EncodeToString(out)
}

func unsealSecret(value string) string {
	if !strings.HasPrefix(value, secretDPAPIPrefix) {
		return value
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, secretDPAPIPrefix))
	if err != nil {
		log.Printf("[config] WARNING: sealed secret is not valid base64: %v", err)
		return value
	}
	out, err := secretUnprotect(raw)
	if err != nil {
		log.Printf("[config] WARNING: could not DPAPI-decrypt a stored secret (another Windows user's config?): %v", err)
		return value
	}
	return string(out)
}

// sealFileConfig encrypts secrets on a throwaway copy right before marshal.
// c.profiles / c.settings in memory always hold plaintext.
func sealFileConfig(fc *fileConfig) {
	for i := range fc.Profiles {
		fc.Profiles[i].IDOrPassword = sealSecret(fc.Profiles[i].IDOrPassword)
		fc.Profiles[i].SubURL = sealSecret(fc.Profiles[i].SubURL)
		// Aether never puts raw WARP private keys in a profile, but its
		// identity command line may carry one when hand-written.
		if fc.Profiles[i].Aether.Command != "" {
			fc.Profiles[i].Aether.Command = sealSecret(fc.Profiles[i].Aether.Command)
		}
	}
	for i := range fc.Settings.Subscriptions {
		fc.Settings.Subscriptions[i].URL = sealSecret(fc.Settings.Subscriptions[i].URL)
	}
}

// unsealFileConfig decrypts secrets after unmarshal. It reports whether any
// legacy plaintext secret was found, so the caller can rewrite the file
// sealed right away.
func unsealFileConfig(fc *fileConfig) (legacyPlaintext bool) {
	dec := func(v string) string {
		if v == "" {
			return v
		}
		if strings.HasPrefix(v, secretDPAPIPrefix) {
			return unsealSecret(v)
		}
		if secretEncryptionAvailable() {
			legacyPlaintext = true
		}
		return v
	}
	for i := range fc.Profiles {
		fc.Profiles[i].IDOrPassword = dec(fc.Profiles[i].IDOrPassword)
		fc.Profiles[i].SubURL = dec(fc.Profiles[i].SubURL)
		fc.Profiles[i].Aether.Command = dec(fc.Profiles[i].Aether.Command)
	}
	for i := range fc.Settings.Subscriptions {
		fc.Settings.Subscriptions[i].URL = dec(fc.Settings.Subscriptions[i].URL)
	}
	return legacyPlaintext
}
