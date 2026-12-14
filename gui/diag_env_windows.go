//go:build windows

package main

import (
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// diagOSVersion names the Windows build a report came from. "Windows 11"
// and "Windows 10" report the same ProductName on some builds, so the
// build number is kept next to it.
func diagOSVersion() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return "unknown"
	}
	defer key.Close()

	name, _, _ := key.GetStringValue("ProductName")
	display, _, _ := key.GetStringValue("DisplayVersion")
	build, _, _ := key.GetStringValue("CurrentBuildNumber")
	ubr, _, _ := key.GetIntegerValue("UBR")

	var parts []string
	if name = strings.TrimSpace(name); name != "" {
		parts = append(parts, name)
	}
	if display = strings.TrimSpace(display); display != "" {
		parts = append(parts, display)
	}
	if build = strings.TrimSpace(build); build != "" {
		if ubr > 0 {
			build = fmt.Sprintf("%s.%d", build, ubr)
		}
		parts = append(parts, "build "+build)
	}
	if len(parts) == 0 {
		return "unknown"
	}
	return strings.Join(parts, " ")
}

// webView2ClientGUID is the Edge WebView2 Runtime's EdgeUpdate client id.
const webView2ClientGUID = `{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`

// diagWebView2Version reads the Evergreen runtime version installed for
// this user or machine. The loader picks per-user first, so the report
// checks the same order the app sees.
func diagWebView2Version() string {
	paths := []struct {
		root registry.Key
		path string
	}{
		{registry.CURRENT_USER, `Software\Microsoft\EdgeUpdate\Clients\` + webView2ClientGUID},
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\` + webView2ClientGUID},
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\EdgeUpdate\Clients\` + webView2ClientGUID},
	}
	for _, p := range paths {
		key, err := registry.OpenKey(p.root, p.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		version, _, err := key.GetStringValue("pv")
		_ = key.Close()
		if err == nil {
			if version = strings.TrimSpace(version); version != "" {
				return version
			}
		}
	}
	return "not installed"
}
