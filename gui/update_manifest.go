package main

// Feature 41: signed update manifest. Release assets are verified against an
// Ed25519 signature made with a key that never leaves the release signer and
// checked here with a public key compiled into NekoGo. The GitHub-published
// SHA-256 digest is still compared when present, but it is no longer the
// trust anchor: a compromised GitHub account cannot forge the manifest.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	updateManifestAssetName = "nekogo-update-manifest.json"
	updateManifestSigName   = "nekogo-update-manifest.json.sig"
	updateManifestMaxBytes  = 1 << 20
)

// updateManifestPublicKeyHex is the Ed25519 public key release manifests are
// signed with. The matching seed is only in the release environment
// (NEKOGO_UPDATE_SIGNING_KEY).
var updateManifestPublicKeyHex = "8904d457c1090e417597ff2cdf9e17bb27a47347cfaaea607c37293e39c2c689"

// updateManifest is the signed content of nekogo-update-manifest.json.
type updateManifest struct {
	Version   string            `json:"version"`
	IssuedAt  string            `json:"issuedAt"`
	Assets    map[string]string `json:"assets"` // asset file name -> lowercase sha256
	Signature string            `json:"-"`      // never part of the signed bytes
}

func normalizeManifestVersion(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

func validSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// buildUpdateManifest hashes every asset in [files] (name -> bytes) into the
// manifest document and returns the canonical manifest bytes.
func buildUpdateManifest(version string, files map[string][]byte) ([]byte, error) {
	m := updateManifest{
		Version:  normalizeManifestVersion(version),
		IssuedAt: time.Now().UTC().Format(time.RFC3339),
		Assets:   make(map[string]string, len(files)),
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == updateManifestAssetName || name == updateManifestSigName {
			continue
		}
		m.Assets[name] = sha256Hex(files[name])
	}
	// encoding/json sorts map keys deterministically.
	return json.MarshalIndent(m, "", "  ")
}

func signUpdateManifest(manifest []byte, seedHex string) (string, error) {
	seed, err := hex.DecodeString(strings.TrimSpace(seedHex))
	if err != nil || len(seed) != ed25519.SeedSize {
		return "", fmt.Errorf("signing key must be %d hex characters (%d bytes)", ed25519.SeedSize*2, ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	sig := ed25519.Sign(priv, manifest)
	return hex.EncodeToString(sig), nil
}

// verifyUpdateManifest checks the detached signature over the exact manifest
// bytes and validates the manifest's shape for [releaseVersion] (when known).
func verifyUpdateManifest(manifestBytes, sigText []byte, pubKeyHex, releaseVersion string) (*updateManifest, error) {
	pub, err := hex.DecodeString(strings.TrimSpace(pubKeyHex))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("embedded update signing key is invalid")
	}
	sig, err := decodeManifestSignature(string(sigText))
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), manifestBytes, sig) {
		return nil, fmt.Errorf("update manifest signature is not valid for the embedded NekoGo signing key")
	}
	var m updateManifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return nil, fmt.Errorf("parse signed update manifest: %w", err)
	}
	if strings.TrimSpace(m.Version) == "" {
		return nil, fmt.Errorf("signed update manifest has no version")
	}
	if releaseVersion != "" && normalizeManifestVersion(m.Version) != normalizeManifestVersion(releaseVersion) {
		return nil, fmt.Errorf("signed update manifest is for version %s, not %s", m.Version, releaseVersion)
	}
	for name, digest := range m.Assets {
		d := strings.ToLower(strings.TrimSpace(digest))
		if !validSHA256Hex(d) {
			return nil, fmt.Errorf("signed update manifest has invalid sha256 for %s", name)
		}
		m.Assets[name] = d
	}
	return &m, nil
}

// decodeManifestSignature accepts hex or base64 detached signatures, with or
// without a trailing newline.
func decodeManifestSignature(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("update manifest signature is empty")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	return nil, fmt.Errorf("update manifest signature is malformed")
}

// updateManifestKey returns the public key to verify with. It is a variable
// so a test can supply its own release key without shipping a test seed.
func (a *App) updateManifestKey() string {
	return updateManifestPublicKeyHex
}

// fetchReleaseAsset reads a small release asset (the manifest/signature) over
// the updater's HTTP client.
func (a *App) fetchReleaseAsset(asset *ghAsset) ([]byte, error) {
	if asset == nil {
		return nil, fmt.Errorf("asset not found")
	}
	req, err := http.NewRequest(http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "NekoGo/"+appVersionValue())
	client := a.updaterCheckClient()
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: HTTP %d", asset.Name, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, updateManifestMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > updateManifestMaxBytes {
		return nil, fmt.Errorf("%s is larger than the %d-byte manifest limit", asset.Name, updateManifestMaxBytes)
	}
	return data, nil
}

// verifiedUpdateManifest fetches and verifies the release's signed manifest.
func (a *App) verifiedUpdateManifest(rel *ghRelease) (*updateManifest, error) {
	if rel == nil {
		return nil, fmt.Errorf("no release to verify")
	}
	var manifestAsset, sigAsset *ghAsset
	for i := range rel.Assets {
		switch rel.Assets[i].Name {
		case updateManifestAssetName:
			manifestAsset = &rel.Assets[i]
		case updateManifestSigName:
			sigAsset = &rel.Assets[i]
		}
	}
	if manifestAsset == nil || sigAsset == nil {
		return nil, fmt.Errorf("release %s has no signed update manifest (%s); refusing to install assets from it", rel.TagName, updateManifestAssetName)
	}
	mb, err := a.fetchReleaseAsset(manifestAsset)
	if err != nil {
		return nil, fmt.Errorf("fetch signed update manifest: %w", err)
	}
	sb, err := a.fetchReleaseAsset(sigAsset)
	if err != nil {
		return nil, fmt.Errorf("fetch signed update manifest signature: %w", err)
	}
	m, err := verifyUpdateManifest(mb, sb, a.updateManifestKey(), rel.TagName)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// verifyForkAssetDigest verifies a downloaded NekoGo release asset against the
// signed manifest AND the GitHub-published digest (when present). Both must
// agree; the signature is what makes the digest trustworthy.
func (a *App) verifyForkAssetDigest(id string, rel *ghRelease, asset *ghAsset, data []byte) error {
	if asset == nil {
		return fmt.Errorf("missing release asset")
	}
	m, err := a.verifiedUpdateManifest(rel)
	if err != nil {
		a.updateLog(id, "error", "[update:"+id+"] ERROR: "+err.Error())
		return err
	}
	want, ok := m.Assets[asset.Name]
	if !ok {
		err := fmt.Errorf("%s is not listed in the signed update manifest for %s; refusing to install", asset.Name, rel.TagName)
		a.updateLog(id, "error", "[update:"+id+"] ERROR: "+err.Error())
		return err
	}
	if published := assetSHA256(asset); published != "" && published != want {
		err := fmt.Errorf("%s: GitHub digest %s does not match signed manifest digest %s; refusing to install", asset.Name, published, want)
		a.updateLog(id, "error", "[update:"+id+"] ERROR: "+err.Error())
		return err
	}
	if got := sha256Hex(data); got != want {
		err := fmt.Errorf("%s: sha256 mismatch against signed manifest (downloaded %s, signed %s); refusing to install", asset.Name, got, want)
		a.updateLog(id, "error", "[update:"+id+"] ERROR: "+err.Error())
		return err
	}
	a.updateLog(id, "info", "[update:"+id+"] "+asset.Name+" verified against the signed update manifest")
	return nil
}
