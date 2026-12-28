//go:build windows

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Elevated relaunch (Windows): privileged driver operations require
// an elevated process. Instead of failing the Connect with
// "run as admin", NekoGo relaunches ITSELF elevated
// (UAC prompt) and the child resumes the pending connect, so one
// click connects. Only stdlib + LazyDLL (same pattern
// as refreshWinINET in sysproxy_windows.go).

// quoteElevateArgs joins argv for ShellExecute the way Windows'
// CommandLineToArgvW parses it back. Profile ids are generated hex,
// but the child also receives ids imported from a backup or a feed, so
// an untrusted id must never split or smuggle extra arguments into the
// elevated command line. Stripping a quote (the old behaviour) was not
// escaping: `a" --connect evil` silently became two arguments.
func quoteElevateArgs(args []string) string {
	q := make([]string, 0, len(args))
	for _, a := range args {
		q = append(q, quoteWindowsArg(a))
	}
	return strings.Join(q, " ")
}

// quoteWindowsArg renders one argument for a Windows command line.
// Backslashes are literal except immediately before a double quote or
// the closing quote, where CommandLineToArgvW treats them as escape
// characters: 2n backslashes + `"` yields n backslashes and a quote
// toggle, while 2n+1 yields n backslashes and a literal quote. Empty
// arguments and anything containing whitespace, a quote or a control
// character must be wrapped in quotes to survive the round trip.
func quoteWindowsArg(s string) string {
	if s == "" {
		return `""`
	}
	needsQuotes := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\v' || r == '"' {
			needsQuotes = true
			break
		}
	}
	if !needsQuotes {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for _, r := range s {
		switch r {
		case '\\':
			backslashes++
		case '"':
			// Double the pending run, then escape the quote itself.
			b.WriteString(strings.Repeat(`\`, backslashes*2+1))
			b.WriteByte('"')
			backslashes = 0
		default:
			b.WriteString(strings.Repeat(`\`, backslashes))
			backslashes = 0
			b.WriteRune(r)
		}
	}
	// A trailing run precedes the closing quote, so every backslash in
	// it is doubled to stay literal.
	b.WriteString(strings.Repeat(`\`, backslashes*2))
	b.WriteByte('"')
	return b.String()
}

// relaunchElevated requests an elevated copy of the current exe with
// the given args via ShellExecute "runas". Nil means the UAC request
// was accepted — the caller must then stop its cores and exit
// promptly so two instances never hold the same ports. A declined
// UAC prompt (or any failure) returns an error and the caller keeps
// running unelevated. A variable (not a plain func) so tests can stub
// the spawn without a UAC prompt.
var relaunchElevated = func(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve exe path: %w", err)
	}
	// Added only by the real launcher, preserving mocked call expectations.
	// The child waits for Shutdown/os.Exit, then competes for the normal mutex.
	args = append(append([]string(nil), args...), "--wait-for-parent", strconv.Itoa(os.Getpid()))
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	params, _ := syscall.UTF16PtrFromString(quoteElevateArgs(args))
	dir, _ := syscall.UTF16PtrFromString("")
	proc := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")
	ret, _, _ := proc.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(dir)),
		uintptr(1), // SW_SHOWNORMAL
	)
	// ShellExecute returns > 32 on success; anything at or below is
	// an error code (including a user-declined UAC prompt).
	if ret <= 32 {
		return fmt.Errorf("elevation request failed (code %d): approve the UAC prompt or right-click NekoGo and choose Run as administrator", ret)
	}
	return nil
}

// guiElevated reports whether THIS process runs elevated. A variable
// (not a direct isGuiElevated call) so tests can force either side
// without touching the process token.
var guiElevated = func() (bool, error) {
	return isGuiElevated()
}

// elevateExiter ends the unelevated parent after a successful
// elevated relaunch. A variable so tests can observe the relaunch
// without killing the test process.
var elevateExiter = func(code int) {
	os.Exit(code)
}

// userIsAdministrator reports whether the current process token is a member
// of the built-in Administrators group, even when UAC has filtered the token
// down to a standard-integrity token. Being in the group is what lets an
// ordinary double-click elevate through the UAC prompt; a standard user would
// be asked for another account's credentials instead, so they are not
// auto-prompted on startup.
var userIsAdministrator = func() bool {
	token := windows.GetCurrentProcessToken()
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false
	}
	// IsMember/CheckTokenMembership only reports enabled groups, so it returns
	// false for an unelevated UAC-filtered token where Administrators is present
	// with SE_GROUP_USE_FOR_DENY_ONLY. Inspect TokenGroups directly: the group
	// SID is still there even when filtered, which is exactly the case startup
	// auto-elevation needs to detect.
	groups, err := token.GetTokenGroups()
	if err != nil {
		return false
	}
	for _, g := range groups.AllGroups() {
		if g.Sid != nil && g.Sid.Equals(admins) {
			return true
		}
	}
	return false
}

// hasNoAutoElevateArg reports the opt-out flag for startup auto-elevation.
func hasNoAutoElevateArg(args []string) bool {
	for _, arg := range args {
		if arg == "--no-auto-elevate" {
			return true
		}
	}
	return false
}

// stripWaitForParentArgs removes an inherited --wait-for-parent argument so
// auto-elevation never hands the child a duplicate/invalid wait PID.
func stripWaitForParentArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--wait-for-parent":
			i++ // drop its value too (if present)
		case strings.HasPrefix(arg, "--wait-for-parent="):
		default:
			out = append(out, arg)
		}
	}
	return out
}

// shouldAutoElevateAtStartup reports whether an unelevated run should
// relaunch itself elevated before initialising the app. Only Windows
// administrator accounts (by token group membership) are prompted; an
// elevation probe error or a declined UAC prompt leaves the app unelevated
// and Connect keeps its own RelaunchAsAdmin handoff.
func shouldAutoElevateAtStartup(args []string) bool {
	if hasNoAutoElevateArg(args) {
		return false
	}
	elevated, err := guiElevated()
	if err != nil || elevated {
		return false
	}
	return userIsAdministrator()
}

// autoElevateAtStartup relaunches this executable elevated with the same
// arguments (minus an inherited parent-wait flag). It returns true when the
// elevated child was launched; the caller must release the single-instance
// guard and exit promptly so the child can take over.
func autoElevateAtStartup(args []string) bool {
	if !shouldAutoElevateAtStartup(args) {
		return false
	}
	if err := relaunchElevated(stripWaitForParentArgs(args)...); err != nil {
		return false
	}
	return true
}
