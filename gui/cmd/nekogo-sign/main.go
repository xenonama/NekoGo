// Command nekogo-sign builds and signs the NekoGo update manifest for a
// release directory. Run from the gui module:
//
//	go run ./cmd/nekogo-sign -key <hex-seed> -version 1.0.0-beta.17 -dir dist -out dist
//
// It writes nekogo-update-manifest.json and nekogo-update-manifest.json.sig
// next to the release assets. The signing seed must never be committed.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	manifestName = "nekogo-update-manifest.json"
	sigName      = "nekogo-update-manifest.json.sig"
)

type manifest struct {
	Version  string            `json:"version"`
	IssuedAt string            `json:"issuedAt"`
	Assets   map[string]string `json:"assets"`
}

func main() {
	key := flag.String("key", os.Getenv("NEKOGO_UPDATE_SIGNING_KEY"), "Ed25519 seed as hex (defaults to NEKOGO_UPDATE_SIGNING_KEY)")
	version := flag.String("version", "", "release version, e.g. 1.0.0-beta.17")
	dir := flag.String("dir", ".", "directory containing the release assets")
	out := flag.String("out", "", "output directory for manifest + signature (default same as -dir)")
	flag.Parse()
	if err := run(*key, *version, *dir, *out); err != nil {
		fmt.Fprintln(os.Stderr, "nekogo-sign:", err)
		os.Exit(1)
	}
}

func run(keyHex, version, dir, outDir string) error {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version == "" {
		return fmt.Errorf("-version is required")
	}
	seed, err := hex.DecodeString(strings.TrimSpace(keyHex))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("-key must be %d hex characters", ed25519.SeedSize*2)
	}
	if outDir == "" {
		outDir = dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	m := manifest{Version: version, IssuedAt: time.Now().UTC().Format(time.RFC3339), Assets: map[string]string{}}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == manifestName || name == sigName || name == "SHA256SUMS.txt" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		m.Assets[name] = hex.EncodeToString(sum[:])
	}
	if len(m.Assets) == 0 {
		return fmt.Errorf("no assets found in %s", dir)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	priv := ed25519.NewKeyFromSeed(seed)
	sig := ed25519.Sign(priv, raw)
	if err := os.WriteFile(filepath.Join(outDir, manifestName), raw, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, sigName), []byte(hex.EncodeToString(sig)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Printf("signed %s for %s (%d assets)\n", manifestName, version, len(m.Assets))
	return nil
}
