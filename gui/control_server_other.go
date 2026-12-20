//go:build !windows

package main

// Feature 49 is Windows-only (named pipes). Other platforms get a no-op
// server so main.go stays portable.

type controlServer struct{}

func (s *controlServer) Close() {}

func (a *App) startControlServer() *controlServer { return nil }
