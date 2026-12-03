//go:build !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// selfHealHiddenLaunch is a no-op outside Windows; the hidden-startup
// state only comes from the Windows self-update helper.
func selfHealHiddenLaunch(*application.WebviewWindow) {}
