package main

import (
	"strings"
	"testing"
)

// TestAetherBeta16LinkImportsThroughProxiesPath reproduces the exact share
// link pasted into Proxies -> Import from Link: preview must list it and
// Import must persist it without dropping or rejecting the profile.
func TestAetherBeta16LinkImportsThroughProxiesPath(t *testing.T) {
	const link = "aether://162.159.192.67:4177?protocol=wg&scan=balanced&ip=v4#beta16"

	p, err := parseOneLink(link)
	if err != nil {
		t.Fatalf("parseOneLink: %v", err)
	}
	if p.Name != "beta16" || p.Address != "162.159.192.67" || p.Port != 4177 ||
		p.Protocol != "aether" || p.Aether.Protocol != "wg" ||
		p.Aether.ScanMode != "balanced" || p.Aether.IPVersion != "v4" {
		t.Fatalf("parsed profile = %+v", p)
	}
	if !usableParsedLink(p, err) {
		t.Fatal("exact aether link was rejected as unusable")
	}

	a := newGeoTestApp(t)
	s := a.store.GetSettings()
	s.GeoIPAutoDetect = false
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}

	res, err := a.PreviewLinks(link)
	if err != nil {
		t.Fatalf("PreviewLinks: %v", err)
	}
	if len(res.Profiles) != 1 || res.Invalid != 0 {
		t.Fatalf("preview = %d profiles, %d invalid, issues=%+v", len(res.Profiles), res.Invalid, res.Issues)
	}
	for _, iss := range res.Issues {
		if iss.Severity == issueError {
			t.Fatalf("preview reported blocking issue: %+v", iss)
		}
	}

	imp, err := a.ImportLinks(link)
	if err != nil {
		t.Fatalf("ImportLinks: %v", err)
	}
	if len(imp.Profiles) != 1 || imp.Invalid != 0 {
		t.Fatalf("import = %d profiles, %d invalid, issues=%+v", len(imp.Profiles), imp.Invalid, imp.Issues)
	}
	saved, ok := a.store.GetProfile(imp.Profiles[0].ID)
	if !ok || saved.Name != "beta16" || saved.Address != "162.159.192.67" || saved.Port != 4177 {
		t.Fatalf("saved profile = %+v (found=%v)", saved, ok)
	}
}

// TestAetherImportUppercaseScheme ensures the scheme match is case-insensitive
// like the other importers, so AETHER:// links are not counted invalid.
func TestAetherImportUppercaseScheme(t *testing.T) {
	const link = "AETHER://162.159.192.67:4177?protocol=wg&scan=balanced&ip=v4#beta16"
	p, err := parseOneLink(link)
	if err != nil {
		t.Fatalf("parseOneLink uppercase scheme: %v", err)
	}
	if p == nil || p.Protocol != "aether" || p.Name != "beta16" {
		t.Fatalf("parsed = %+v", p)
	}
}

// TestAetherLinkErrorsNameTheProblem keeps import diagnostics useful when a
// malformed aether link is pasted.
func TestAetherLinkErrorsNameTheProblem(t *testing.T) {
	link := "aether://not a host?protocol=wg#bad"
	if _, err := parseOneLink(link); err == nil {
		t.Fatal("malformed aether link was accepted")
	} else if !strings.Contains(strings.ToLower(err.Error()), "aether") && !strings.Contains(strings.ToLower(err.Error()), "url") {
		t.Fatalf("unhelpful parse error: %v", err)
	}
}
