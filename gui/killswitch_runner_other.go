//go:build !windows

package main

import "fmt"

func runPowerShellEncoded(script string) (string, error) {
	return "", fmt.Errorf("kill switch uses Windows Filtering Platform and is only available on Windows")
}
