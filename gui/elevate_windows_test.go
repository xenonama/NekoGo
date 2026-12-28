//go:build windows

package main

import (
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// parseElevateCommandLine splits a ShellExecute parameter string the
// same way the relaunched child will (CommandLineToArgvW), so the
// round-trip test exercises the real parser rather than restating the
// quoting rules.
func parseElevateCommandLine(t *testing.T, cmd string) []string {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(cmd)
	if err != nil {
		t.Fatalf("encode command line %q: %v", cmd, err)
	}
	var argc int32
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	r, _, callErr := shell32.NewProc("CommandLineToArgvW").Call(
		uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&argc)))
	if r == 0 {
		t.Fatalf("CommandLineToArgvW(%q): %v", cmd, callErr)
	}
	defer kernel32.NewProc("LocalFree").Call(r)
	// Storing the returned pointer through a *uintptr keeps vet's
	// unsafeptr check happy: the conversion is on &argv (a real Go
	// pointer), not on the uintptr the syscall returned.
	var argv **uint16
	*(*uintptr)(unsafe.Pointer(&argv)) = r
	ptrs := unsafe.Slice(argv, int(argc))
	out := make([]string, argc)
	for i := range ptrs {
		out[i] = windows.UTF16PtrToString(ptrs[i])
	}
	return out
}

// TestQuoteElevateArgsRoundTrips: every argument, including hostile
// ones an imported profile id could carry, must come back unchanged
// from the parser the elevated child uses. This is the security
// property: an id may not split into extra --connect/--flag arguments.
// TestUserIsAdministratorDetectsUacFilteredAdminGroup: a normal (unelevated)
// launch of an administrator account carries Administrators as a deny-only
// SID. CheckTokenMembership/Token.IsMember reports false for that token, so
// startup auto-elevation must inspect TokenGroups directly.
func TestUserIsAdministratorDetectsUacFilteredAdminGroup(t *testing.T) {
	token := windows.GetCurrentProcessToken()
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := token.GetTokenGroups()
	if err != nil {
		t.Fatal(err)
	}
	present, denyOnly := false, false
	for _, g := range groups.AllGroups() {
		if g.Sid != nil && g.Sid.Equals(admins) {
			present = true
			if g.Attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY != 0 {
				denyOnly = true
			}
		}
	}
	if !present || !denyOnly {
		t.Skip("current test token is not a UAC-filtered administrator token")
	}
	if !userIsAdministrator() {
		t.Fatal("userIsAdministrator() = false for a token carrying the deny-only Administrators SID")
	}
}

// TestAutoElevateAtStartup: an unelevated Windows administrator account
// (token in Administrators, UAC-filtered) relaunches elevated at startup
// with the original arguments, without an inherited --wait-for-parent; an
// already elevated process, a non-admin user, an opt-out flag, or a failed
// UAC request never triggers a relaunch.
func TestAutoElevateAtStartup(t *testing.T) {
	oldElevated := guiElevated
	oldAdmin := userIsAdministrator
	oldRelaunch := relaunchElevated
	t.Cleanup(func() {
		guiElevated = oldElevated
		userIsAdministrator = oldAdmin
		relaunchElevated = oldRelaunch
	})

	var calls [][]string
	relaunchErr := error(nil)
	guiElevated = func() (bool, error) { return false, nil }
	userIsAdministrator = func() bool { return true }
	relaunchElevated = func(args ...string) error {
		calls = append(calls, append([]string(nil), args...))
		return relaunchErr
	}

	args := []string{"--connect", "abc", "--wait-for-parent", "4242", "--wait-for-parent=99", "--no-auto-connect"}
	if !autoElevateAtStartup(args) {
		t.Fatal("autoElevateAtStartup = false, want true for unelevated admin")
	}
	if len(calls) != 1 {
		t.Fatalf("relaunch calls = %v, want 1", calls)
	}
	want := []string{"--connect", "abc", "--no-auto-connect"}
	if strings.Join(calls[0], "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("relaunch args = %q, want %q", calls[0], want)
	}

	calls = nil
	guiElevated = func() (bool, error) { return true, nil }
	if autoElevateAtStartup(args) || len(calls) != 0 {
		t.Fatalf("already elevated relaunched: calls=%v", calls)
	}

	guiElevated = func() (bool, error) { return false, nil }
	userIsAdministrator = func() bool { return false }
	if autoElevateAtStartup(args) || len(calls) != 0 {
		t.Fatalf("non-admin relaunched: calls=%v", calls)
	}

	userIsAdministrator = func() bool { return true }
	if autoElevateAtStartup([]string{"--no-auto-elevate"}) || len(calls) != 0 {
		t.Fatalf("opt-out flag relaunched: calls=%v", calls)
	}

	relaunchErr = syscall.ERROR_ACCESS_DENIED
	if autoElevateAtStartup(args) {
		t.Fatal("autoElevateAtStartup = true after UAC declined, want false")
	}
	if len(calls) != 1 {
		t.Fatalf("declined UAC calls = %v, want one attempt", calls)
	}
}

func TestQuoteElevateArgs(t *testing.T) {
	if got := quoteElevateArgs([]string{"--connect", "abc"}); got != "--connect abc" {
		t.Fatalf("got %q", got)
	}
	if got := quoteElevateArgs([]string{"--connect", "a b"}); got != `--connect "a b"` {
		t.Fatalf("got %q, want quoted", got)
	}
	if got := quoteElevateArgs([]string{"--connect", ""}); got != `--connect ""` {
		t.Fatalf("got %q, want an empty argument preserved", got)
	}
	// A quote is escaped, never stripped: stripping turned one crafted
	// id into two arguments on the elevated command line.
	if got := quoteElevateArgs([]string{"--connect", `a"b`}); got != `--connect "a\"b"` {
		t.Fatalf("got %q, want the quote escaped", got)
	}
	if got := quoteElevateArgs([]string{"--connect", `a b\`}); got != `--connect "a b\\"` {
		t.Fatalf("got %q, want the trailing backslash doubled", got)
	}
}

func TestQuoteElevateArgsRoundTrips(t *testing.T) {
	cases := [][]string{
		{"--connect", "abc"},
		{"--no-auto-connect"},
		{"--connect", "a b"},
		{"--connect", `a"b`},
		{"--connect", `"`},
		{"--connect", `a" --connect evil`},
		{"--connect", ""},
		{"--connect", `trailing\`},
		{"--connect", `a b\`},
		{"--connect", `trailing\ space`},
		{"--connect", `\\server\share`},
		{"--connect", "tab\there"},
		{"--connect", "new\nline"},
		{"--connect", `quote" mid\`},
		{"--connect", `\\\"`},
		{"--connect", "normal", "--wait-for-parent", "4242"},
	}
	for _, in := range cases {
		got := quoteElevateArgs(in)
		parsed := parseElevateCommandLine(t, got)
		if strings.Join(parsed, "\x00") != strings.Join(in, "\x00") {
			t.Errorf("quoteElevateArgs(%q) = %q, parsed back as %q", in, got, parsed)
		}
	}
}
