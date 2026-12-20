package main

// aether_identity.go — passphrase-encrypted export/import of the Aether
// WARP identity folder (feature 17). The package is a gzip tar of the
// identity files in aetherWorkDir (aether.toml and the WARP key files),
// sealed with AES-256-GCM under a key derived from the passphrase with
// PBKDF2-HMAC-SHA256. Import validates every staged key file before it
// replaces anything, so a wrong passphrase or tampered file leaves the
// working identities untouched.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	aetherIdentityMagic      = "NEKOAETH"
	aetherIdentityVersion    = byte(1)
	aetherIdentityMinPass    = 8
	aetherIdentityIterations = 210000
	aetherIdentitySaltLen    = 16
	aetherIdentityMaxFile    = 1 << 20 // 1 MiB per identity file
	aetherIdentityMaxTotal   = 8 << 20
)

// AetherIdentityImportResult summarizes a successful import.
type AetherIdentityImportResult struct {
	Files      []string `json:"files"`
	Count      int      `json:"count"`
	ImportedAt string   `json:"importedAt"`
}

type aetherIdentityManifest struct {
	Format     string   `json:"format"`
	Version    int      `json:"version"`
	ExportedAt string   `json:"exportedAt"`
	Files      []string `json:"files"`
}

func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen
	var out []byte
	var buf [4]byte
	for block := 1; block <= numBlocks; block++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(buf[:], uint32(block))
		prf.Write(buf[:])
		u := prf.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iterations; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// aetherIdentityKeyFiles lists the identity files present directly in
// [workDir] (regular files only; subdirectories such as tor-state are
// runtime state, not WARP identity).
func aetherIdentityKeyFiles(workDir string) ([]string, error) {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no Aether identity folder at %q", workDir)
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".previous") || strings.HasSuffix(name, ".tmp") {
			continue
		}
		// Only identity/config files, never logs or runtime junk.
		if !strings.HasSuffix(strings.ToLower(name), ".toml") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no WARP/Aether identity files found in %q", workDir)
	}
	return names, nil
}

// sealAetherIdentityDir archives and encrypts [workDir]'s identity files.
func sealAetherIdentityDir(workDir, passphrase string) ([]byte, error) {
	if len([]byte(passphrase)) < aetherIdentityMinPass {
		return nil, fmt.Errorf("passphrase must be at least %d characters", aetherIdentityMinPass)
	}
	names, err := aetherIdentityKeyFiles(workDir)
	if err != nil {
		return nil, err
	}
	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	manifest := aetherIdentityManifest{
		Format:     "nekogo-aether-identity",
		Version:    1,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Files:      names,
	}
	mb, _ := json.MarshalIndent(manifest, "", "  ")
	if err := writeTarEntry(tw, "manifest.json", mb, 0o600); err != nil {
		return nil, err
	}
	total := 0
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(workDir, name))
		if err != nil {
			return nil, err
		}
		total += len(data)
		if len(data) > aetherIdentityMaxFile || total > aetherIdentityMaxTotal {
			return nil, fmt.Errorf("identity file %q is too large to package", name)
		}
		if err := writeTarEntry(tw, name, data, 0o600); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	salt := make([]byte, aetherIdentitySaltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	key := pbkdf2SHA256([]byte(passphrase), salt, aetherIdentityIterations, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	header := make([]byte, 0, len(aetherIdentityMagic)+1+aetherIdentitySaltLen+len(nonce))
	header = append(header, aetherIdentityMagic...)
	header = append(header, aetherIdentityVersion)
	header = append(header, salt...)
	header = append(header, nonce...)
	sealed := gcm.Seal(nil, nonce, tarBuf.Bytes(), header)
	out := append(header, sealed...)
	return out, nil
}

func writeTarEntry(tw *tar.Writer, name string, data []byte, mode int64) error {
	hdr := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: time.Now()}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// unsealAetherIdentity decrypts a package into its tar.gz bytes.
func unsealAetherIdentity(payload []byte, passphrase string) ([]byte, error) {
	if len([]byte(passphrase)) < aetherIdentityMinPass {
		return nil, fmt.Errorf("passphrase must be at least %d characters", aetherIdentityMinPass)
	}
	minHeader := len(aetherIdentityMagic) + 1 + aetherIdentitySaltLen + 12 + 16
	if len(payload) < minHeader {
		return nil, fmt.Errorf("not a NekoGo Aether identity package")
	}
	if string(payload[:len(aetherIdentityMagic)]) != aetherIdentityMagic {
		return nil, fmt.Errorf("not a NekoGo Aether identity package")
	}
	if payload[len(aetherIdentityMagic)] != aetherIdentityVersion {
		return nil, fmt.Errorf("unsupported Aether identity package version %d", payload[len(aetherIdentityMagic)])
	}
	off := len(aetherIdentityMagic) + 1
	salt := payload[off : off+aetherIdentitySaltLen]
	off += aetherIdentitySaltLen
	header := payload[:off+12]
	nonce := payload[off : off+12]
	off += 12
	ciphertext := payload[off:]
	key := pbkdf2SHA256([]byte(passphrase), salt, aetherIdentityIterations, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, header)
	if err != nil {
		return nil, fmt.Errorf("wrong passphrase or corrupted identity package")
	}
	return plain, nil
}

type identityFile struct {
	name string
	data []byte
}

// unpackAetherIdentity reads and validates the archive entries without
// touching disk. Only safe base names of TOML identity files are taken.
func unpackAetherIdentity(targz []byte) ([]identityFile, error) {
	gz, err := gzip.NewReader(bytes.NewReader(targz))
	if err != nil {
		return nil, fmt.Errorf("identity package archive is unreadable: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var files []identityFile
	seen := map[string]bool{}
	total := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("identity package archive is unreadable: %w", err)
		}
		name := hdr.Name
		if name == "manifest.json" {
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if filepath.Base(name) != name || name == "." || name == ".." ||
			!strings.HasSuffix(strings.ToLower(name), ".toml") {
			return nil, fmt.Errorf("identity package contains an unsafe entry %q", name)
		}
		if hdr.Size < 0 || hdr.Size > aetherIdentityMaxFile {
			return nil, fmt.Errorf("identity file %q is too large", name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, aetherIdentityMaxFile+1))
		if err != nil {
			return nil, err
		}
		if len(data) > aetherIdentityMaxFile {
			return nil, fmt.Errorf("identity file %q is too large", name)
		}
		total += len(data)
		if total > aetherIdentityMaxTotal {
			return nil, fmt.Errorf("identity package is too large")
		}
		if seen[name] {
			return nil, fmt.Errorf("identity package repeats %q", name)
		}
		seen[name] = true
		files = append(files, identityFile{name: name, data: data})
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("identity package contains no identity files")
	}
	return files, nil
}

// importAetherIdentityDir decrypts, validates and atomically installs a
// package into [workDir], keeping existing files on any validation error
// and rolling back a partial move.
func importAetherIdentityDir(workDir string, payload []byte, passphrase string) ([]string, error) {
	plain, err := unsealAetherIdentity(payload, passphrase)
	if err != nil {
		return nil, err
	}
	files, err := unpackAetherIdentity(plain)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(filepath.Dir(workDir), ".aether-identity-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	valid := 0
	for _, f := range files {
		p := filepath.Join(staging, f.name)
		if err := os.WriteFile(p, f.data, 0o600); err != nil {
			return nil, err
		}
		if isKnownAetherIdentityFile(f.name) {
			if _, ok := aetherKeyRead(p); !ok {
				return nil, fmt.Errorf("identity file %q is not a readable WARP identity", f.name)
			}
			valid++
		}
	}
	if valid == 0 {
		return nil, fmt.Errorf("identity package contains no readable WARP identity")
	}
	previous := func(name string) string {
		return filepath.Join(workDir, ".identity-previous-"+name)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.name)
	}
	var moved, aside []string
	undo := func() {
		for _, name := range moved {
			_ = os.Remove(filepath.Join(workDir, name))
		}
		for _, name := range aside {
			_ = os.Rename(previous(name), filepath.Join(workDir, name))
		}
	}
	for _, name := range names {
		live := filepath.Join(workDir, name)
		if _, err := os.Lstat(live); err == nil {
			if err := os.Rename(live, previous(name)); err != nil {
				undo()
				return nil, err
			}
			aside = append(aside, name)
		}
		if err := aetherKeyCopy(filepath.Join(staging, name), live); err != nil {
			undo()
			return nil, err
		}
		moved = append(moved, name)
	}
	for _, name := range aside {
		_ = os.Remove(previous(name))
	}
	sort.Strings(names)
	return names, nil
}

func isKnownAetherIdentityFile(name string) bool {
	if name == "aether.toml" {
		return true
	}
	for _, f := range aetherKeyFiles {
		if f.name == name {
			return true
		}
	}
	return false
}

// AetherExportIdentity packages the WARP/Aether identity folder into a
// passphrase-encrypted blob, base64-encoded for the frontend download.
func (a *App) AetherExportIdentity(passphrase string) (string, error) {
	workDir := aetherWorkDir()
	blob, err := sealAetherIdentityDir(workDir, passphrase)
	if err != nil {
		return "", err
	}
	if a := a; a != nil {
		a.emitLog("aether", "info", "exported WARP/Aether identity package (encrypted)")
	}
	return base64.StdEncoding.EncodeToString(blob), nil
}

// AetherImportIdentity decrypts a base64 package and installs its
// identity files. Refuses while the Aether engine, a scan or a key
// renewal is running so nothing reads half-replaced identities.
func (a *App) AetherImportIdentity(dataBase64, passphrase string) (AetherIdentityImportResult, error) {
	res := AetherIdentityImportResult{}
	if a == nil || a.store == nil {
		return res, fmt.Errorf("app is not configured")
	}
	if a.aetherMgr != nil && a.aetherMgr.Running() {
		return res, fmt.Errorf("disconnect the running Aether tunnel before importing identities")
	}
	if a.aetherScanRunning() {
		return res, fmt.Errorf("wait for the Aether scan to finish before importing identities")
	}
	if a.aetherKeysRunning() {
		return res, fmt.Errorf("wait for the WARP key renewal to finish before importing identities")
	}
	dataBase64 = strings.TrimSpace(dataBase64)
	if dataBase64 == "" {
		return res, fmt.Errorf("identity package is empty")
	}
	payload, err := base64.StdEncoding.DecodeString(dataBase64)
	if err != nil {
		return res, fmt.Errorf("identity package is not valid base64")
	}
	names, err := importAetherIdentityDir(aetherWorkDir(), payload, passphrase)
	if err != nil {
		return res, err
	}
	res.Files = names
	res.Count = len(names)
	res.ImportedAt = time.Now().Format(time.RFC3339)
	a.emitLog("aether", "info", fmt.Sprintf("imported %d Aether identity file(s)", len(names)))
	return res, nil
}
