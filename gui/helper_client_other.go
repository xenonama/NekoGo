//go:build !windows

package main

import (
	"errors"
	"io"
	"os/exec"
	"sync"
)

// Non-Windows builds have no privilege split/elevated helper. The shared
// kill-switch/status code still reads the helper globals, so they exist here
// as empty state.

var (
	helperMu     sync.Mutex
	activeHelper *helperClient
	helperClosed bool
)

type helperProc struct {
	pid int
}

func (p *helperProc) Kill() error { return errors.New("elevated helper is Windows-only") }
func (p *helperProc) Wait() error { return errors.New("elevated helper is Windows-only") }

type helperStdin struct{}

func (s *helperStdin) Write(p []byte) (int, error) {
	return 0, errors.New("elevated helper is Windows-only")
}
func (s *helperStdin) Close() error { return nil }

type helperClient struct {
	pid int
}

func currentHelper() *helperClient { return nil }
func helperAvailable() bool        { return false }
func ensureElevatedHelper() (*helperClient, error) {
	return nil, errors.New("elevated helper is only available on Windows")
}
func runElevatedHelperIfRequested(args []string) (bool, error) { return false, nil }

func (c *helperClient) spawn(spec helperSpawnSpec) (*helperProc, *helperStdin, io.ReadCloser, error) {
	return nil, nil, nil, errors.New("elevated helper is only available on Windows")
}
func (c *helperClient) call(req helperRequest) (helperResponse, error) {
	return helperResponse{}, errors.New("elevated helper is only available on Windows")
}
func (c *helperClient) killSwitchOp(op, statePath, auditPath string, exes []string) ([]byte, error) {
	return nil, errors.New("elevated helper is only available on Windows")
}

func registerHelperCmd(cmd *exec.Cmd, p *helperProc) {}
func helperProcFor(cmd *exec.Cmd) *helperProc        { return nil }
func killCmd(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
func waitCmd(cmd *exec.Cmd) error { return cmd.Wait() }
func cmdPID(cmd *exec.Cmd) int {
	if cmd != nil && cmd.Process != nil {
		return cmd.Process.Pid
	}
	return 0
}
func cmdAlive(cmd *exec.Cmd) bool { return cmd != nil && cmd.Process != nil }
