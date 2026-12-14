//go:build !windows

package main

import "runtime"

func diagOSVersion() string { return runtime.GOOS }

func diagWebView2Version() string { return "n/a (WebView2 is Windows-only)" }
