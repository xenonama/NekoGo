//go:build windows

package main

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestStartupInfoHidesWindow(t *testing.T) {
	cases := []struct {
		name  string
		flags uint32
		show  uint16
		want  bool
	}{
		{"no startup show state", 0, windows.SW_HIDE, false},
		{"hidden", windows.STARTF_USESHOWWINDOW, windows.SW_HIDE, true},
		{"normal", windows.STARTF_USESHOWWINDOW, windows.SW_SHOWNORMAL, false},
		{"minimized", windows.STARTF_USESHOWWINDOW, windows.SW_SHOWMINIMIZED, false},
		{"maximized", windows.STARTF_USESHOWWINDOW, windows.SW_SHOWMAXIMIZED, false},
		{"hidden without the flag", windows.STARTF_USESTDHANDLES, windows.SW_HIDE, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			si := &windows.StartupInfo{Flags: tc.flags, ShowWindow: tc.show}
			if got := startupInfoHidesWindow(si); got != tc.want {
				t.Fatalf("startupInfoHidesWindow(flags=%#x, show=%d) = %v, want %v", tc.flags, tc.show, got, tc.want)
			}
		})
	}
}
