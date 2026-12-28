//go:build !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// installWindowIcons is a no-op outside Windows; the platform toolkits use
// application.Options.Icon directly.
func installWindowIcons(*application.WebviewWindow) {}
