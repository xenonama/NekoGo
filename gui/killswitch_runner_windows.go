//go:build windows

package main

import (
	"encoding/base64"
	"fmt"
	"os/exec"
	"strings"
	"unicode/utf16"
)

// runPowerShellEncoded runs one PowerShell script with an encoded command so
// no quoting or shell-injection issue can reach the host shell.
func runPowerShellEncoded(script string) (string, error) {
	u := utf16.Encode([]rune(script))
	raw := make([]byte, 0, len(u)*2)
	for _, c := range u {
		raw = append(raw, byte(c), byte(c>>8))
	}
	enc := base64.StdEncoding.EncodeToString(raw)
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", enc)
	setHideWindow(cmd)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			return "", fmt.Errorf("%v: %s", err, text)
		}
		return "", err
	}
	// Warnings go to the same combined stream; return only the JSON-looking
	// trailing line when one exists.
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
			return line, nil
		}
	}
	return text, nil
}
