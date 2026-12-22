//go:build !windows

package main

// Non-Windows platforms have no Windows DACL on aether's identity files.

func repairAetherIdentityACLs(string) {}

func repairAetherIdentityACLsAfterRun(string, <-chan struct{}) {}

func prepareAetherIdentityDir(string) (string, []string, error) { return "", nil, nil }

func wrapAetherIdentityAccessError(err error, _ string) error { return err }
