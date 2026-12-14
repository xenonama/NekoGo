package main

import "testing"

// missingProfile returns a profile that passes every other rule so each
// test can change exactly one field.
func missingProfile() Profile {
	return Profile{
		Name:         "node",
		Protocol:     "vless",
		Address:      "example.org",
		Port:         443,
		IDOrPassword: "11111111-1111-1111-1111-111111111111",
		TLS:          true,
		Network:      "ws",
	}
}

func issueMessages(v ProfileValidation) []string {
	var out []string
	for _, issue := range v.Issues {
		out = append(out, issue.Message)
	}
	return out
}

func hasMessage(v ProfileValidation, want string) bool {
	for _, msg := range issueMessages(v) {
		if msg == want {
			return true
		}
	}
	return false
}

func TestProfileValidationAcceptsCompleteProfile(t *testing.T) {
	if v := profileValidation(missingProfile()); !v.OK {
		t.Fatalf("complete profile rejected: %+v", v.Issues)
	}
}

func TestProfileValidationRejectsMissingCredentials(t *testing.T) {
	for _, proto := range []string{"vless", "vmess", "trojan", "shadowsocks"} {
		p := missingProfile()
		p.Protocol = proto
		p.IDOrPassword = ""
		p.Method = "aes-256-gcm"
		v := profileValidation(p)
		if v.OK {
			t.Errorf("%s without a credential passed validation", proto)
		}
		if len(v.Issues) == 0 {
			t.Errorf("%s produced no issue", proto)
		}
	}
}

func TestProfileValidationRejectsUnsupportedFlow(t *testing.T) {
	p := missingProfile()
	p.Flow = "xtls-rprx-direct"
	if v := profileValidation(p); v.OK {
		t.Fatal("a removed xtls flow passed validation")
	}
	p.Flow = "xtls-rprx-vision"
	if v := profileValidation(p); !v.OK {
		t.Fatalf("the supported vision flow was rejected: %+v", v.Issues)
	}
}

func TestProfileValidationRealityNeedsPublicKey(t *testing.T) {
	p := missingProfile()
	p.RealityEnabled = true
	v := profileValidation(p)
	if v.OK {
		t.Fatal("REALITY without a public key passed validation")
	}
	if !hasMessage(v, "REALITY needs a public key") {
		t.Fatalf("missing REALITY key issue: %+v", v.Issues)
	}
	p.RealityPubKey = "pubkey"
	p.RealityShortID = "0123"
	if got := profileValidation(p); !got.OK {
		t.Fatalf("complete REALITY profile rejected: %+v", got.Issues)
	}
}

func TestProfileValidationRejectsSpoofIncompatibleProfile(t *testing.T) {
	p := missingProfile()
	p.Core = CoreSpoof
	p.Network = "quic"
	p.TLS = true
	if v := profileValidation(p); v.OK {
		t.Fatal("spoof profile on quic passed validation")
	}
}

func TestValidateProfileFlagsLoopbackMixedPort(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := store.GetSettings()
	s.MixedPort = 2080
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	app := &App{store: store}

	p := missingProfile()
	p.Address = "127.0.0.1"
	p.Port = 2080
	v := app.ValidateProfile(p)
	if v.OK {
		t.Fatal("a profile dialing the mixed port passed validation")
	}
	if !hasMessage(v, "port 2080 is where NekoGo's local inbound listens; a profile dialing it loops back into the proxy (change the profile port or Mixed port)") {
		t.Fatalf("missing mixed-port conflict: %+v", v.Issues)
	}

	// A remote endpoint may use the same number; only loopback is a loop.
	p.Address = "example.org"
	if v := app.ValidateProfile(p); !v.OK {
		t.Fatalf("remote profile on port 2080 rejected: %+v", v.Issues)
	}

	// A spoof profile keeps the loopback port only as link metadata: the
	// engine dials remote:443, so sharing the mixed port is not a loop.
	p.Address = "127.0.0.1"
	p.Core = CoreSpoof
	if v := app.ValidateProfile(p); !v.OK {
		t.Fatalf("spoof profile rejected for a port it never dials: %+v", v.Issues)
	}
}

func TestIssuesForProfilesReportsEachFinding(t *testing.T) {
	p := missingProfile()
	p.IDOrPassword = ""
	p.Flow = "xtls-rprx-direct"
	issues := issuesForProfiles([]Profile{p})
	if len(issues) < 2 {
		t.Fatalf("issues = %+v, want the credential and flow findings", issues)
	}
	for _, issue := range issues {
		if issue.Profile != p.Name {
			t.Errorf("issue %+v does not name the profile", issue)
		}
		if issue.Severity != issueError {
			t.Errorf("issue %+v severity = %q, want error", issue, issue.Severity)
		}
	}
}

func TestPreviewIssuesIncludePortConflicts(t *testing.T) {
	store, err := NewConfigStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := store.GetSettings()
	s.MixedPort = 2080
	if err := store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	app := &App{store: store}
	p := missingProfile()
	p.Address = "127.0.0.1"
	p.Port = 2080
	issues := app.previewIssues([]Profile{p})
	for _, issue := range issues {
		if issue.Profile == p.Name && issue.Severity == issueError &&
			issue.Message == "port 2080 is where NekoGo's local inbound listens; a profile dialing it loops back into the proxy (change the profile port or Mixed port)" {
			return
		}
	}
	t.Fatalf("preview issues = %+v, want the mixed-port conflict", issues)
}
