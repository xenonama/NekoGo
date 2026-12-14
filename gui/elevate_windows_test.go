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
