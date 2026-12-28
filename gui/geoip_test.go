package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oschwald/maxminddb-golang"
)

// skipUnlessStockGeoDB skips when path is absent or is not a stock MaxMind
// GeoLite2-Country DB. A hand-"Customized" routing DB carries unknown
// mappings (Loyalsoldier's Country.mmdb mapped 8.8.8.8 -> "GOOGLE" and
// Cloudflare ranges -> "CLOUDFLARE"), so it is not a valid fixture for
// asserting the canonical 8.8.8.8 -> US result. Against a genuine DB the
// assertion still runs, so this never masks a reader bug.
func skipUnlessStockGeoDB(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Skip("no real GeoLite2 DB present")
	}
	db, err := maxminddb.Open(path)
	if err != nil {
		t.Skipf("GeoLite2 DB at %s is unreadable: %v", path, err)
	}
	defer db.Close()
	md := db.Metadata
	if md.DatabaseType != "GeoLite2-Country" || strings.Contains(strings.ToLower(md.Description["en"]), "custom") {
		t.Skipf("%s is not a stock GeoLite2-Country DB (type=%q desc=%q); replace it with a genuine MaxMind DB to exercise this test", path, md.DatabaseType, md.Description["en"])
	}
}

// All tests run WITHOUT a real .mmdb (the user places it later), except
// TestGeoIPRealDB which skips when absent.

// TestSplitRecordRejectsMalformedCode — a corrupt/customized routing DB
// can return a non-ISO string (e.g. "GOOGLE" or "CLOUDFLARE"). splitRecord
// must accept only two-letter alpha-2 codes and degrade everything else to
// empty so garbage never reaches the UI.
func TestSplitRecordRejectsMalformedCode(t *testing.T) {
	cases := []struct {
		raw      string
		wantCode string
	}{
		{"us", "US"},
		{"  de ", "DE"},
		{"GB", "GB"},
		{"", ""},
		{"GOOGLE", ""},
		{"USA", ""},
		{"U", ""},
		{"U1", ""},
		{"1S", ""},
		{"ÜS", ""},
	}
	for _, c := range cases {
		var rec geoCountryRecord
		rec.Country.ISOCode = c.raw
		rec.Country.Names = map[string]string{"en": "Example"}
		code, name, err := splitRecord(rec)
		if err != nil {
			t.Fatalf("splitRecord(%q) err = %v", c.raw, err)
		}
		if code != c.wantCode {
			t.Fatalf("splitRecord(%q) code = %q, want %q", c.raw, code, c.wantCode)
		}
		if code == "" && name != "" {
			t.Fatalf("splitRecord(%q) dropped code but kept name %q", c.raw, name)
		}
	}
}

// TestSplitRecordFallsBackToRegisteredCountry — stock GeoLite2-Country
// stores anycast/registration-only ranges (Cloudflare IPv4/IPv6) in
// registered_country with no country object. splitRecord must use that
// fallback, while a valid country still wins and malformed values stay
// rejected.
func TestSplitRecordFallsBackToRegisteredCountry(t *testing.T) {
	rec := geoCountryRecord{}
	rec.RegisteredCountry.ISOCode = "US"
	rec.RegisteredCountry.Names = map[string]string{"en": "United States"}
	code, name, err := splitRecord(rec)
	if err != nil || code != "US" || name != "United States" {
		t.Fatalf("registered-only record = (%q, %q, %v), want US/United States", code, name, err)
	}

	rec.Country.ISOCode = "CLOUDFLARE"
	code, name, err = splitRecord(rec)
	if err != nil || code != "US" || name != "United States" {
		t.Fatalf("vendor country + registered = (%q, %q, %v), want US/United States", code, name, err)
	}

	rec.Country = geoCountryInfo{ISOCode: "DE", Names: map[string]string{"en": "Germany"}}
	code, name, err = splitRecord(rec)
	if err != nil || code != "DE" || name != "Germany" {
		t.Fatalf("physical country must win = (%q, %q, %v), want DE/Germany", code, name, err)
	}

	bad := geoCountryRecord{
		Country:           geoCountryInfo{ISOCode: "GOOGLE"},
		RegisteredCountry: geoCountryInfo{ISOCode: "NOT_ISO"},
	}
	code, name, err = splitRecord(bad)
	if err != nil || code != "" || name != "" {
		t.Fatalf("malformed record = (%q, %q, %v), want empty", code, name, err)
	}
}

// TestGeoIPMissingDB — missing file degrades: not available, empty lookup.
func TestGeoIPMissingDB(t *testing.T) {
	// Isolate from any user-placed DB: resolveDBPath auto-discovers
	// ./assets/GeoLite2-Country.mmdb relative to CWD, so run from an
	// empty dir to prove the missing-DB path regardless of the asset.
	t.Chdir(t.TempDir())
	g := NewGeoIP("Z:\\definitely\\not\\here\\GeoLite2-Country.mmdb")
	if g.Available() {
		t.Fatal("Available() = true with a missing DB")
	}
	code, name, err := g.Lookup("8.8.8.8")
	if err != nil {
		t.Fatalf("Lookup err = %v", err)
	}
	if code != "" || name != "" {
		t.Fatalf("Lookup = (%q, %q), want empty", code, name)
	}
	if g.DBPath() != "" {
		t.Fatalf("DBPath = %q, want empty", g.DBPath())
	}
}

// TestGeoIPPrivateIP — private/loopback space has no country.
func TestGeoIPPrivateIP(t *testing.T) {
	g := NewGeoIP("Z:\\definitely\\not\\here\\GeoLite2-Country.mmdb")
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "::1", ""} {
		code, name, err := g.Lookup(host)
		if err != nil {
			t.Fatalf("Lookup(%q) err = %v", host, err)
		}
		if code != "" || name != "" {
			t.Fatalf("Lookup(%q) = (%q, %q), want empty", host, code, name)
		}
	}
}

// TestGeoIPHostnameResolution — localhost resolves to loopback only.
func TestGeoIPHostnameResolution(t *testing.T) {
	g := NewGeoIP("Z:\\definitely\\not\\here\\GeoLite2-Country.mmdb")
	code, name, err := g.Lookup("localhost")
	if err != nil {
		t.Fatalf("Lookup(localhost) err = %v", err)
	}
	if code != "" || name != "" {
		t.Fatalf("Lookup(localhost) = (%q, %q), want empty", code, name)
	}
}

func newGeoTestApp(t *testing.T) *App {
	t.Helper()
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return NewApp(store, make(chan LogEntry, 512))
}

// TestDetectCountryNoDB — no DB: profile comes back unchanged, no error.
func TestDetectCountryNoDB(t *testing.T) {
	t.Chdir(t.TempDir()) // no auto-discovered assets DB (see TestGeoIPMissingDB)
	a := newGeoTestApp(t)
	saved, err := a.store.SaveProfile(Profile{Name: "t", Address: "8.8.8.8", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.DetectCountry(saved.ID)
	if err != nil {
		t.Fatalf("DetectCountry err = %v", err)
	}
	if got.CountryCode != "" || got.CountryName != "" {
		t.Fatalf("CountryCode = %q, CountryName = %q, want empty", got.CountryCode, got.CountryName)
	}
	if _, err := a.DetectCountry("no-such-id"); err == nil {
		t.Fatal("DetectCountry(bad id) err = nil, want error")
	}
}

// TestRefreshAllCountriesNoDB — Updated=0, Skipped=N, Failed=0, no error.
func TestRefreshAllCountriesNoDB(t *testing.T) {
	t.Chdir(t.TempDir()) // no auto-discovered assets DB (see TestGeoIPMissingDB)
	a := newGeoTestApp(t)
	for _, p := range []Profile{
		{Name: "a", Address: "1.1.1.1", Port: 443},
		{Name: "b", Address: "9.9.9.9", Port: 443},
		{Name: "c", Address: "10.9.9.9", Port: 443}, // private -> skip
	} {
		if _, err := a.store.SaveProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	res, err := a.RefreshAllCountries()
	if err != nil {
		t.Fatalf("RefreshAllCountries err = %v", err)
	}
	if res.Updated != 0 || res.Skipped != 3 || res.Failed != 0 {
		t.Fatalf("result = %+v, want {Updated:0 Skipped:3 Failed:0}", res)
	}
	// GeoIPStatus mirrors the degraded state.
	st, err := a.GeoIPStatus()
	if err != nil {
		t.Fatalf("GeoIPStatus err = %v", err)
	}
	if st.Available {
		t.Fatal("GeoIPStatus.Available = true, want false")
	}
	// ClearCountries on empty countries is a no-op success.
	if err := a.ClearCountries(); err != nil {
		t.Fatalf("ClearCountries err = %v", err)
	}
}

// TestGeoIPRealDB — optional: runs only when a stock user-placed DB exists.
func TestGeoIPRealDB(t *testing.T) {
	skipUnlessStockGeoDB(t, "assets/GeoLite2-Country.mmdb")
	g := NewGeoIP("assets/GeoLite2-Country.mmdb")
	if !g.Available() {
		t.Fatal("Available() = false with a real DB present")
	}
	code, _, err := g.Lookup("8.8.8.8")
	if err != nil {
		t.Fatalf("Lookup err = %v", err)
	}
	if code != "US" {
		t.Fatalf("Lookup(8.8.8.8) = %q, want US", code)
	}
}

// TestGeoIPShippedDBResolvesCDNEndpoints guards the shipped asset itself:
// it must be a genuine GeoLite2-Country database (not a routing DB with
// vendor category codes), and it must resolve Cloudflare ranges used by
// Decoy222 / IPv6 oob / SNI-spoofing / Aether / F&F configs through the
// registered_country fallback so those profiles get a flag.
func TestGeoIPShippedDBResolvesCDNEndpoints(t *testing.T) {
	path := "assets/GeoLite2-Country.mmdb"
	if _, err := os.Stat(path); err != nil {
		t.Skip("no GeoLite2 DB present")
	}
	db, err := maxminddb.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	md := db.Metadata
	desc := md.Description["en"]
	db.Close()
	if md.DatabaseType != "GeoLite2-Country" || strings.Contains(strings.ToLower(desc), "custom") {
		t.Fatalf("shipped %s is not a genuine GeoLite2-Country DB (type=%q desc=%q); a customized routing DB labels CDN ranges with vendor codes instead of ISO countries", path, md.DatabaseType, desc)
	}

	g := NewGeoIP(path)
	cases := []struct {
		host, wantCode, wantName string
	}{
		{"188.114.98.0", "US", "United States"},              // Cloudflare IPv4 (F&F)
		{"162.159.192.4", "US", "United States"},             // Cloudflare WARP/Aether two-hop outer hop
		{"2606:4700:4408::ac40:9bd1", "US", "United States"}, // Cloudflare IPv6 (IPv6 oob)
		{"104.16.124.96", "US", "United States"},             // Cloudflare IPv4 (Decoy222/SNI spoof)
		{"8.8.8.8", "US", "United States"},                   // Google
		{"5.9.1.1", "DE", "Germany"},                         // ordinary host
	}
	for _, c := range cases {
		code, name, err := g.Lookup(c.host)
		if err != nil {
			t.Errorf("Lookup(%s) err = %v", c.host, err)
			continue
		}
		if code != c.wantCode || name != c.wantName {
			t.Errorf("Lookup(%s) = (%q, %q), want (%q, %q)", c.host, code, name, c.wantCode, c.wantName)
		}
	}
}

// TestGeoIPConcurrentReloadAndLookup — BUG-021: lookups must hold the
// RLock for their whole duration so a concurrent Configure/Reload
// cannot close the reader under them. Hammer both sides from 8
// goroutines; run with -race.
func TestGeoIPConcurrentReloadAndLookup(t *testing.T) {
	g := NewGeoIP("Z:\\definitely\\not\\here\\GeoLite2-Country.mmdb")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				switch (i + j) % 5 {
				case 0:
					_, _, _ = g.Lookup("8.8.8.8")
				case 1:
					_, _, _ = g.Lookup("example.com")
				case 2:
					g.Configure("")
				case 3:
					_ = g.Reload()
				default:
					_ = g.Available()
					_ = g.DBPath()
					_ = g.LastErr()
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestNewestExistingPrefersTheUpdatedCopy — the portable build ships the
// GeoLite2 DB twice (bin\ and next to the exe) while the updater only
// rewrites the latter, so resolving by folder order kept serving the
// stale bin\ copy after every "successful" GeoIP update.
func TestNewestExistingPrefersTheUpdatedCopy(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	inBin := filepath.Join(bin, "GeoLite2-Country.mmdb")
	nextToExe := filepath.Join(dir, "GeoLite2-Country.mmdb")
	for _, p := range []string{inBin, nextToExe} {
		if err := os.WriteFile(p, []byte("db"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	set := func(p string, ts time.Time) {
		t.Helper()
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	set(inBin, old)
	set(nextToExe, time.Now())
	if got := newestExisting([]string{inBin, nextToExe}); got != nextToExe {
		t.Fatalf("updated copy next to the exe: got %q, want %q", got, nextToExe)
	}

	set(inBin, time.Now())
	set(nextToExe, old)
	if got := newestExisting([]string{inBin, nextToExe}); got != inBin {
		t.Fatalf("updated copy in bin: got %q, want %q", got, inBin)
	}

	missing := filepath.Join(dir, "assets", "GeoLite2-Country.mmdb")
	if got := newestExisting([]string{missing, nextToExe}); got != nextToExe {
		t.Fatalf("missing candidates must be skipped: got %q, want %q", got, nextToExe)
	}
	if got := newestExisting([]string{missing}); got != "" {
		t.Fatalf("nothing exists: got %q, want empty", got)
	}
	if got := newestExisting([]string{bin}); got != "" {
		t.Fatalf("a directory must never be picked: got %q, want empty", got)
	}
}

// TestGeoIPUpdateWhileMapped — the updater renames a freshly downloaded DB
// over the one the detector has open. On Windows the reader memory-maps the
// file, so this asserts the install order really works there: the rename
// succeeds despite the live mapping, and the Reload that follows serves the
// new file.
func TestGeoIPUpdateWhileMapped(t *testing.T) {
	skipUnlessStockGeoDB(t, "assets/GeoLite2-Country.mmdb")
	raw, err := os.ReadFile("assets/GeoLite2-Country.mmdb")
	if err != nil {
		t.Skip("no real GeoLite2 DB present")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "GeoLite2-Country.mmdb")
	if err := os.WriteFile(dbPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	g := NewGeoIP(dbPath)
	if !g.Available() {
		t.Fatalf("Available() = false with a real DB, lastErr = %v", g.LastErr())
	}

	// Mirrors installFile: temp file next to the target, then rename over it
	// while the reader still holds the old mapping.
	tmp := filepath.Join(dir, ".update-test")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		t.Fatalf("renaming over a mapped DB failed: %v", err)
	}
	if err := g.Reload(); err != nil {
		t.Fatalf("Reload err = %v", err)
	}
	if !g.Available() {
		t.Fatalf("reader not usable after the swap, lastErr = %v", g.LastErr())
	}
	if got := g.DBPath(); got != dbPath {
		t.Fatalf("DBPath after swap = %q, want %q", got, dbPath)
	}
	code, _, err := g.Lookup("8.8.8.8")
	if err != nil {
		t.Fatalf("Lookup err = %v", err)
	}
	if code != "US" {
		t.Fatalf("Lookup(8.8.8.8) = %q, want US", code)
	}
}

// TestRefreshCountriesHonorsCancel — BUG-024: a lookup cancelled
// mid-flight must surface as an error and must NOT write a stale
// profile afterwards. The countryLookup seam injects a slow fake.
func TestRefreshCountriesHonorsCancel(t *testing.T) {
	old := countryLookup
	defer func() { countryLookup = old }()
	release := make(chan struct{})
	lookupDone := make(chan struct{})
	countryLookup = func(a *App, p *Profile) (bool, error) {
		defer close(lookupDone)
		<-release // blocks until the test lets go
		p.CountryCode = "DE"
		p.CountryName = "Germany"
		return true, nil
	}
	a := newGeoTestApp(t)
	saved, err := a.store.SaveProfile(Profile{Name: "slow", Address: "8.8.8.8", Port: 443})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	type rr struct {
		upd bool
		err error
	}
	done := make(chan rr, 1)
	go func() {
		upd, _, err := a.refreshOneCountry(ctx, saved)
		done <- rr{upd, err}
	}()
	cancel() // abort while the lookup is still blocked
	select {
	case r := <-done:
		if r.err == nil {
			t.Fatal("cancelled refresh returned nil error, want ctx error")
		}
		if r.upd {
			t.Fatal("cancelled refresh counted as success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("refreshOneCountry did not abort on cancel")
	}
	close(release) // let the stranded lookup finish; nobody receives (buffered)
	<-lookupDone   // gate: the stranded goroutine has read the seam var
	// and returned, so reassigning it below cannot race.
	cur, ok := a.store.GetProfile(saved.ID)
	if !ok {
		t.Fatal("profile vanished")
	}
	if cur.CountryCode != "" {
		t.Fatalf("stale save after cancel: CountryCode = %q, want empty", cur.CountryCode)
	}

	// Happy path still persists (no regression from the rework).
	countryLookup = func(a *App, p *Profile) (bool, error) {
		p.CountryCode = "DE"
		p.CountryName = "Germany"
		return true, nil
	}
	upd, code, err := a.refreshOneCountry(context.Background(), saved)
	if err != nil {
		t.Fatalf("happy-path refresh err = %v", err)
	}
	if !upd || code != "DE" {
		t.Fatalf("happy-path refresh = (%v, %q), want (true, DE)", upd, code)
	}
	cur2, _ := a.store.GetProfile(saved.ID)
	if cur2.CountryCode != "DE" {
		t.Fatalf("happy-path CountryCode = %q, want DE", cur2.CountryCode)
	}
}

// TestRefreshOneCountryKeepsConcurrentEdits — a country lookup can take
// seconds, and the refresh used to write back the copy it took BEFORE the
// lookup, silently reverting any edit the user saved in between (and
// RefreshAllCountries then persisted that revert to config.json).
func TestRefreshOneCountryKeepsConcurrentEdits(t *testing.T) {
	old := countryLookup
	defer func() { countryLookup = old }()
	a := newGeoTestApp(t)
	saved, err := a.store.SaveProfile(Profile{Name: "orig", Address: "8.8.8.8", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	countryLookup = func(a *App, p *Profile) (bool, error) {
		// A user edit lands while the lookup is in flight.
		edited := *p
		edited.Name = "renamed"
		edited.Address = "1.1.1.1"
		if _, err := a.store.SaveProfile(edited); err != nil {
			t.Errorf("concurrent save: %v", err)
		}
		p.CountryCode = "DE"
		p.CountryName = "Germany"
		now := time.Now()
		p.CountryAt = &now
		return true, nil
	}
	upd, code, err := a.refreshOneCountry(context.Background(), saved)
	if err != nil {
		t.Fatalf("refreshOneCountry: %v", err)
	}
	if !upd || code != "DE" {
		t.Fatalf("refresh = (%v, %q), want (true, DE)", upd, code)
	}
	cur, ok := a.store.GetProfile(saved.ID)
	if !ok {
		t.Fatal("profile vanished")
	}
	if cur.Name != "renamed" || cur.Address != "1.1.1.1" {
		t.Fatalf("concurrent edit reverted: name=%q address=%q", cur.Name, cur.Address)
	}
	if cur.CountryCode != "DE" || cur.CountryName != "Germany" || cur.CountryAt == nil {
		t.Fatalf("country not stamped: %+v", cur)
	}
}

// TestGeoIPReloadErrorContract: Reload used to return nil whatever
// happened, so an updater that had just replaced the file could not tell a
// clean swap from a database that will not open. A present-but-unopenable
// file must now report, while a still-missing one stays quiet — degrading
// to "unknown country" without a DB is the documented behaviour, not a
// failure.
func TestGeoIPReloadErrorContract(t *testing.T) {
	dir := t.TempDir()
	broken := filepath.Join(dir, "GeoLite2-Country.mmdb")
	if err := os.WriteFile(broken, []byte("<html>403 — not a database</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := NewGeoIP(broken)
	if g.Available() {
		t.Fatal("Available() = true with an unopenable file")
	}
	err := g.Reload()
	if err == nil {
		t.Fatal("Reload() = nil, want the open failure reported")
	}
	if !strings.Contains(err.Error(), "MaxMind") {
		t.Fatalf("Reload err = %v, want the reader's own message", err)
	}

	t.Chdir(dir)
	missing := NewGeoIP(`Z:\definitely\not\here\GeoLite2-Country.mmdb`)
	if err := missing.Reload(); err != nil {
		t.Fatalf("Reload with no database anywhere = %v, want nil", err)
	}
	if err := missing.LastErr(); !errors.Is(err, errGeoIPNoDB) {
		t.Fatalf("LastErr = %v, want the no-database sentinel", err)
	}
}

// TestValidateMMDBBytes pins the gate the GeoIP updater runs before it
// touches the installed file: real bytes and trailing padding pass, the
// shapes a CDN or an LFS-enabled mirror can hand back do not.
func TestValidateMMDBBytes(t *testing.T) {
	raw, err := os.ReadFile("assets/GeoLite2-Country.mmdb")
	if err != nil {
		t.Skip("no real GeoLite2 DB present")
	}
	for _, good := range [][]byte{raw, append(append([]byte{}, raw...), "padding"...), append(append([]byte{}, raw...), 0)} {
		if err := validateMMDBBytes(good); err != nil {
			t.Errorf("valid database of %d bytes refused: %v", len(good), err)
		}
	}
	for _, bad := range []struct {
		name string
		data []byte
	}{
		{"empty", []byte{}},
		{"error page", []byte("<html>see vless://a-link</html>")},
		{"lfs pointer", []byte("#!GITLFS version https://git-lfs.github.com/spec/v1\noid sha256:0\nsize 1\n")},
		{"truncated", raw[:len(raw)/2]},
		{"header only", raw[:64]},
	} {
		if err := validateMMDBBytes(bad.data); err == nil {
			t.Errorf("%s accepted as a database, want refusal", bad.name)
		}
	}
}

// TestSaveProfileDetectsCountryImmediately — adding a config resolves and
// stamps its country before SaveProfile returns, so the caller/UI receives
// the flag right away. Re-saving the same address must not re-query DNS;
// changing the address must invalidate and re-detect the country.
func TestSaveProfileDetectsCountryImmediately(t *testing.T) {
	old := countryLookup
	defer func() { countryLookup = old }()
	calls := 0
	countryLookup = func(a *App, p *Profile) (bool, error) {
		calls++
		switch p.Address {
		case "185.51.200.2":
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		case "77.88.0.1":
			p.CountryCode, p.CountryName = "RU", "Russia"
			return true, nil
		}
		return false, nil
	}
	a := newGeoTestApp(t)
	saved, err := a.SaveProfile(Profile{
		Name: "country-add", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.CountryCode != "IR" || saved.CountryName != "Iran" || saved.CountryAt == nil {
		t.Fatalf("new profile country = (%q, %q, %v), want IR/Iran with timestamp",
			saved.CountryCode, saved.CountryName, saved.CountryAt)
	}
	if calls != 1 {
		t.Fatalf("lookup calls after add = %d, want 1", calls)
	}

	// Editing an unrelated field on the same address keeps the cached flag
	// and must not pay for another DNS lookup.
	saved.Name = "country-add-renamed"
	edited, err := a.SaveProfile(saved)
	if err != nil {
		t.Fatal(err)
	}
	if edited.CountryCode != "IR" || calls != 1 {
		t.Fatalf("same-address edit: country=%q calls=%d, want IR/1", edited.CountryCode, calls)
	}

	// Changing the address clears the stale flag and resolves the new one.
	edited.Address = "77.88.0.1"
	changed, err := a.SaveProfile(edited)
	if err != nil {
		t.Fatal(err)
	}
	if changed.CountryCode != "RU" || changed.CountryName != "Russia" || calls != 2 {
		t.Fatalf("address change: country=(%q,%q) calls=%d, want RU/Russia/2",
			changed.CountryCode, changed.CountryName, calls)
	}
	got, ok := a.store.GetProfile(changed.ID)
	if !ok || got.CountryCode != "RU" || got.CountryName != "Russia" || got.CountryAt == nil {
		t.Fatalf("stored profile country not updated: %+v", got)
	}
}

// TestSaveProfileCountryAutoDetectOff — with the GeoIP auto-detect setting
// off, adding a config must not run a country lookup.
func TestSaveProfileCountryAutoDetectOff(t *testing.T) {
	old := countryLookup
	defer func() { countryLookup = old }()
	calls := 0
	countryLookup = func(a *App, p *Profile) (bool, error) {
		calls++
		p.CountryCode, p.CountryName = "DE", "Germany"
		return true, nil
	}
	a := newGeoTestApp(t)
	s := a.store.GetSettings()
	s.GeoIPAutoDetect = false
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	saved, err := a.SaveProfile(Profile{
		Name: "no-auto", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || saved.CountryCode != "" {
		t.Fatalf("auto-detect off: calls=%d country=%q, want 0/empty", calls, saved.CountryCode)
	}
}

// TestImportLinksDetectsCountryImmediately — imported configs get their
// country stamped before the import returns instead of waiting for a later
// background refresh, so the Proxies tab immediately shows flags.
func TestImportLinksDetectsCountryImmediately(t *testing.T) {
	old := countryLookup
	defer func() { countryLookup = old }()
	countryLookup = func(a *App, p *Profile) (bool, error) {
		if p.Address == "185.51.200.2" {
			p.CountryCode, p.CountryName = "IR", "Iran"
			return true, nil
		}
		return false, nil
	}
	a := newGeoTestApp(t)
	res, err := a.ImportLinks("vless://aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee@185.51.200.2:443?security=tls&type=ws&path=%2F#CountryImport")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Profiles) != 1 || res.Invalid != 0 {
		t.Fatalf("import = %d profiles, %d invalid; want 1/0", len(res.Profiles), res.Invalid)
	}
	got := res.Profiles[0]
	if got.CountryCode != "IR" || got.CountryName != "Iran" || got.CountryAt == nil {
		t.Fatalf("imported country = (%q, %q, %v), want IR/Iran with timestamp",
			got.CountryCode, got.CountryName, got.CountryAt)
	}
	stored, ok := a.store.GetProfile(got.ID)
	if !ok || stored.CountryCode != "IR" || stored.CountryName != "Iran" || stored.CountryAt == nil {
		t.Fatalf("stored imported country not set: %+v", stored)
	}
}

// TestImportCountryLookupTimeoutDoesNotBlock — a slow/unreachable address
// must not hang the import: after importCountryTimeout the profile is still
// saved (unflagged) and the caller returns.
func TestImportCountryLookupTimeoutDoesNotBlock(t *testing.T) {
	old := countryLookup
	defer func() { countryLookup = old }()
	oldTimeout := importCountryTimeout
	importCountryTimeout = 50 * time.Millisecond
	defer func() { importCountryTimeout = oldTimeout }()

	release := make(chan struct{})
	finished := make(chan struct{})
	countryLookup = func(a *App, p *Profile) (bool, error) {
		defer close(finished)
		<-release
		p.CountryCode, p.CountryName = "IR", "Iran"
		return true, nil
	}
	a := newGeoTestApp(t)
	start := time.Now()
	saved, bad, failed, issues := a.saveImportedProfiles([]Profile{{
		Name: "slow-country", Core: CoreSingBox, Protocol: "vless",
		Address: "185.51.200.2", Port: 443,
	}}, map[string]bool{})
	elapsed := time.Since(start)
	close(release)
	<-finished
	if elapsed > 2*time.Second {
		t.Fatalf("import waited %v, want it capped near 50ms", elapsed)
	}
	if len(saved) != 1 || bad != 0 || failed || len(issues) != 0 {
		t.Fatalf("import result: saved=%d bad=%d failed=%v issues=%v", len(saved), bad, failed, issues)
	}
	if saved[0].CountryCode != "" {
		t.Fatalf("timed-out profile country = %q, want empty", saved[0].CountryCode)
	}
	if got, ok := a.store.GetProfile(saved[0].ID); !ok || got.CountryCode != "" {
		t.Fatalf("timed-out stored profile = %+v (ok=%v)", got, ok)
	}
}
