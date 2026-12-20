//go:build windows

package main

// Feature 49: authenticated named-pipe control socket. Each request carries
// the 256-bit token stored in <configDir>/control-token (mode 0600); the pipe
// DACL restricts connections to the current user and SYSTEM. Supported
// commands: connect <id>, disconnect, status, switch <id>, scan.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"nekogo/controlproto"
)

type controlServer struct {
	app     *App
	name    string
	token   string
	mu      sync.Mutex
	closing bool
	listen  windows.Handle
	done    chan struct{}
}

func (a *App) controlTokenPath() string {
	if a == nil || a.store == nil {
		return ""
	}
	return filepath.Join(a.store.Dir(), controlproto.TokenFile)
}

func loadOrCreateControlToken(path string) (string, error) {
	if data, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(data)); len(tok) >= 32 {
			return tok, nil
		}
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// startControlServer starts the control pipe listener in the background.
func (a *App) startControlServer() *controlServer {
	name, err := controlproto.PipeName()
	if err != nil {
		a.emitLog("control", "warn", fmt.Sprintf("control socket disabled: %v", err))
		return nil
	}
	token, err := loadOrCreateControlToken(a.controlTokenPath())
	if err != nil {
		a.emitLog("control", "warn", fmt.Sprintf("control socket disabled: token: %v", err))
		return nil
	}
	s := &controlServer{app: a, name: name, token: token, done: make(chan struct{})}
	go s.serve()
	a.emitLog("control", "info", fmt.Sprintf("control socket ready: \\\\.\\pipe\\%s", name))
	return s
}

func (s *controlServer) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.closing = true
	h := s.listen
	s.listen = 0
	s.mu.Unlock()
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
}

func (s *controlServer) serve() {
	defer close(s.done)
	for {
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		h, err := listenPipe(s.name)
		if err != nil {
			s.mu.Lock()
			closing := s.closing
			s.mu.Unlock()
			if closing {
				return
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			_ = windows.CloseHandle(h)
			return
		}
		s.listen = h
		s.mu.Unlock()
		_, err = acceptPipe(h)
		s.mu.Lock()
		if s.listen == h {
			s.listen = 0
		}
		closing := s.closing
		s.mu.Unlock()
		if err != nil {
			_ = windows.CloseHandle(h)
			if closing {
				return
			}
			continue
		}
		go s.handleConn(newLineConn(pipeFile(h)))
	}
}

func (s *controlServer) handleConn(conn *lineConn) {
	defer conn.Close()
	line, err := conn.ReadLine()
	if err != nil {
		return
	}
	var req controlproto.Request
	if err := json.Unmarshal(line, &req); err != nil {
		s.write(conn, controlproto.Response{Error: "invalid request JSON"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.token)) != 1 {
		s.write(conn, controlproto.Response{Error: "authentication failed"})
		return
	}
	res, err := s.exec(req)
	if err != nil {
		s.write(conn, controlproto.Response{Error: err.Error()})
		return
	}
	raw, _ := json.Marshal(res)
	s.write(conn, controlproto.Response{OK: true, Result: raw})
}

func (s *controlServer) write(conn *lineConn, resp controlproto.Response) {
	raw, _ := json.Marshal(resp)
	_ = conn.WriteLine(raw)
}

func (s *controlServer) exec(req controlproto.Request) (any, error) {
	a := s.app
	arg := strings.TrimSpace(req.Arg)
	switch strings.ToLower(strings.TrimSpace(req.Cmd)) {
	case "ping":
		return map[string]any{"pong": true}, nil
	case "status":
		return a.controlStatus(), nil
	case "connect":
		id := arg
		if id == "" {
			id = a.store.GetSettings().ActiveProfileID
		}
		if id == "" {
			return nil, errors.New("connect requires a profile id")
		}
		if err := a.Connect(id); err != nil {
			return nil, err
		}
		return a.controlStatus(), nil
	case "disconnect":
		if err := a.Disconnect(); err != nil {
			return nil, err
		}
		return a.controlStatus(), nil
	case "switch":
		if arg == "" {
			return nil, errors.New("switch requires a profile id")
		}
		if _, ok := a.store.GetProfile(arg); !ok {
			return nil, fmt.Errorf("profile %q not found", arg)
		}
		if err := a.store.SetActiveProfileID(arg); err != nil {
			return nil, err
		}
		_, _, running := a.cores.Status()
		if running {
			if err := a.Connect(arg); err != nil {
				return nil, err
			}
		}
		return a.controlStatus(), nil
	case "scan":
		return a.controlScan(arg)
	default:
		return nil, fmt.Errorf("unknown command %q (use connect, disconnect, status, switch, scan)", req.Cmd)
	}
}

func (a *App) controlStatus() map[string]any {
	st := a.Status()
	settings := a.store.GetSettings()
	activeName := ""
	if p, ok := a.store.GetProfile(settings.ActiveProfileID); ok {
		activeName = p.Name
	}
	st["activeProfile"] = settings.ActiveProfileID
	st["activeProfileName"] = activeName
	st["profileCount"] = len(a.store.ListProfiles())
	st["killSwitch"] = settings.KillSwitch
	st["killSwitchArmed"] = killSwitchReadStateFile(a.killSwitchStatePath())
	helperMu.Lock()
	st["helperConnected"] = activeHelper != nil
	helperMu.Unlock()
	if pr := a.PrivilegeStatus(); pr.Elevated {
		st["elevated"] = true
	}
	return st
}

func killSwitchReadStateFile(path string) bool {
	st, ok := killSwitchReadState(path)
	return ok && st.Armed
}

func (a *App) controlScan(arg string) (any, error) {
	var p Profile
	if arg != "" {
		got, ok := a.store.GetProfile(arg)
		if !ok {
			return nil, fmt.Errorf("profile %q not found", arg)
		}
		p = got
	} else {
		p = a.aetherScanDefaultProfile()
	}
	results, err := a.AetherScanProfileEndpoints(p, 20, 4000)
	if err != nil {
		return nil, err
	}
	ranked, _ := a.AetherRankedScanResults()
	return map[string]any{"endpoints": results, "ranked": ranked}, nil
}
