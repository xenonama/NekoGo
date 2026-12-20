//go:build !windows

package main

import "fmt"

// DPAPI is Windows-only. Off Windows there is no user-scoped OS key store to
// wrap credentials with, so sealing fails and the caller keeps plaintext
// (matching the historical cross-platform behaviour).
func dpapiCall(protect bool, data []byte, entropy []byte) ([]byte, error) {
	return nil, fmt.Errorf("dpapi: only available on Windows")
}
