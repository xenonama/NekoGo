//go:build windows

package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

var (
	helperMu       sync.Mutex
	activeHelper   *helperClient
	helperClosed   bool
	helperLaunchFn = launchWindowsElevatedProcess
)

type helperChild struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

type helperServer struct {
	conn  *lineConn
	wmu   sync.Mutex
	mu    sync.Mutex
	kids  map[int]*helperChild
	token string
	audit string
	// authed is set only after a successful hello; every other operation is
	// refused until then so a pre-handshake connection cannot spawn children
	// or touch the firewall.
	authed bool
}

func (s *helperServer) send(resp helperResponse) {
	raw, err := json.Marshal(resp)
	if err != nil {
		return
	}
	s.wmu.Lock()
	_ = s.conn.WriteLine(raw)
	s.wmu.Unlock()
}

func (s *helperServer) pump(pid int, stream string, r io.ReadCloser) {
	defer r.Close()
	buf := make([]byte, 16*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.send(helperResponse{
				Event:  "out",
				PID:    pid,
				Stream: stream,
				Data:   base64.StdEncoding.EncodeToString(buf[:n]),
			})
		}
		if err != nil {
			return
		}
	}
}

func (s *helperServer) handleSpawn(req helperRequest) {
	cmd := exec.Command(req.Exe, req.Args...)
	cmd.Dir = req.Dir
	if len(req.Env) > 0 {
		cmd.Env = req.Env
	}
	var stdin io.WriteCloser
	var stdout, stderr io.ReadCloser
	var err error
	if req.Stdin {
		if stdin, err = cmd.StdinPipe(); err != nil {
			s.send(helperResponse{ID: req.ID, OK: false, Error: err.Error()})
			return
		}
	}
	if req.Stdout {
		if stdout, err = cmd.StdoutPipe(); err != nil {
			s.send(helperResponse{ID: req.ID, OK: false, Error: err.Error()})
			return
		}
	}
	if req.Stderr {
		if stderr, err = cmd.StderrPipe(); err != nil {
			s.send(helperResponse{ID: req.ID, OK: false, Error: err.Error()})
			return
		}
	}
	setHideWindow(cmd)
	if err := cmd.Start(); err != nil {
		s.send(helperResponse{ID: req.ID, OK: false, Error: err.Error()})
		return
	}
	pid := cmd.Process.Pid
	s.mu.Lock()
	s.kids[pid] = &helperChild{cmd: cmd, stdin: stdin}
	s.mu.Unlock()
	appendAuditFile(s.audit, HelperAuditEntry{
		Actor:  "helper",
		Action: "spawn",
		Detail: fmt.Sprintf("pid=%d exe=%s", pid, req.Exe),
		OK:     true,
	})
	// Reply first so the client has the PID registered before output frames
	// start arriving.
	s.send(helperResponse{ID: req.ID, OK: true, PID: pid})
	if stdout != nil {
		go s.pump(pid, "stdout", stdout)
	}
	if stderr != nil {
		go s.pump(pid, "stderr", stderr)
	}
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		kid := s.kids[pid]
		delete(s.kids, pid)
		s.mu.Unlock()
		if kid != nil && kid.stdin != nil {
			_ = kid.stdin.Close()
		}
		ev := helperResponse{Event: "exit", PID: pid}
		if err != nil {
			ev.Error = err.Error()
			if ee, ok := err.(*exec.ExitError); ok {
				ev.Exit = ee.ExitCode()
			}
		}
		s.send(ev)
	}()
}

func (s *helperServer) handleKill(req helperRequest) {
	s.mu.Lock()
	kid := s.kids[req.PID]
	s.mu.Unlock()
	if kid == nil {
		s.send(helperResponse{ID: req.ID, OK: false, Error: fmt.Sprintf("unknown pid %d", req.PID)})
		return
	}
	err := kid.cmd.Process.Kill()
	if err != nil {
		s.send(helperResponse{ID: req.ID, OK: false, Error: err.Error()})
		return
	}
	appendAuditFile(s.audit, HelperAuditEntry{Actor: "helper", Action: "kill", Detail: fmt.Sprintf("pid=%d", req.PID), OK: true})
	s.send(helperResponse{ID: req.ID, OK: true})
}

func (s *helperServer) handleRequest(req helperRequest) (handled bool) {
	if req.Op != "hello" && !s.authed {
		s.send(helperResponse{ID: req.ID, OK: false, Error: "helper not authenticated"})
		return true
	}
	switch req.Op {
	case "hello":
		if req.Token == "" || subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.token)) != 1 {
			s.send(helperResponse{ID: req.ID, OK: false, Error: "helper token mismatch"})
			return true
		}
		s.authed = true
		appendAuditFile(s.audit, HelperAuditEntry{Actor: "helper", Action: "hello", Detail: "elevated helper connected and authenticated", OK: true})
		s.send(helperResponse{ID: req.ID, OK: true, PID: os.Getpid()})
		return true
	case "ping":
		s.send(helperResponse{ID: req.ID, OK: true})
		return true
	case "spawn":
		s.handleSpawn(req)
		return true
	case "kill":
		s.handleKill(req)
		return true
	case "stdin":
		raw, err := base64.StdEncoding.DecodeString(req.Data)
		if err == nil {
			s.mu.Lock()
			kid := s.kids[req.PID]
			s.mu.Unlock()
			if kid != nil && kid.stdin != nil {
				_, _ = kid.stdin.Write(raw)
			}
		}
		return req.ID == 0
	case "stdin_eof":
		s.mu.Lock()
		kid := s.kids[req.PID]
		s.mu.Unlock()
		if kid != nil && kid.stdin != nil {
			_ = kid.stdin.Close()
		}
		return req.ID == 0
	case "killswitch_enable", "killswitch_disable", "killswitch_status", "killswitch_test":
		var result any
		var err error
		switch req.Op {
		case "killswitch_enable":
			result, err = killSwitchEnable(req.StatePath, req.AuditPath, req.EngineExes)
		case "killswitch_disable":
			err = killSwitchDisable(req.StatePath, req.AuditPath)
			if err == nil {
				result, err = killSwitchQuery(req.StatePath, req.AuditPath)
			}
		case "killswitch_status":
			result, err = killSwitchQuery(req.StatePath, req.AuditPath)
		case "killswitch_test":
			result = killSwitchSelfTest(req.StatePath, req.AuditPath)
		}
		if err != nil {
			s.send(helperResponse{ID: req.ID, OK: false, Error: err.Error()})
			return true
		}
		raw, _ := json.Marshal(result)
		s.send(helperResponse{ID: req.ID, OK: true, Result: raw})
		return true
	default:
		s.send(helperResponse{ID: req.ID, OK: false, Error: "unknown helper op " + req.Op})
		return true
	}
}

func (s *helperServer) close() {
	s.mu.Lock()
	kids := s.kids
	s.kids = map[int]*helperChild{}
	s.mu.Unlock()
	for _, kid := range kids {
		_ = kid.cmd.Process.Kill()
	}
	_ = s.conn.Close()
}

// parseHelperArgs extracts --flag=value / --flag value options.
func parseHelperArgs(args []string) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			continue
		}
		if k, v, ok := strings.Cut(a, "="); ok {
			out[k] = v
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			out[a] = args[i+1]
			i++
		} else {
			out[a] = "1"
		}
	}
	return out
}

// runElevatedHelperIfRequested is called first in main(); it returns handled
// true when this process is the elevated helper.
func runElevatedHelperIfRequested(args []string) (bool, error) {
	flags := parseHelperArgs(args)
	if flags[helperFlag] == "" {
		return false, nil
	}
	pipeName := flags[helperPipeFlag]
	token := flags[helperTokenFlag]
	audit := flags[helperAuditFlag]
	if pipeName == "" || token == "" {
		return true, fmt.Errorf("elevated helper requires --helper-pipe and --helper-token")
	}
	_ = os.Setenv("NEKOGO_HELPER_MODE", "1")
	h, err := dialPipe(pipeName, 30*time.Second)
	if err != nil {
		return true, err
	}
	conn := newLineConn(pipeFile(h))
	s := &helperServer{conn: conn, kids: map[int]*helperChild{}, token: token, audit: audit}
	defer s.close()
	for {
		line, err := conn.ReadLine()
		if err != nil {
			return true, nil
		}
		if len(line) == 0 {
			continue
		}
		var req helperRequest
		if json.Unmarshal(line, &req) != nil {
			continue
		}
		s.handleRequest(req)
		if req.Op == "hello" && subtle.ConstantTimeCompare([]byte(req.Token), []byte(token)) != 1 {
			return true, nil
		}
	}
}

// ensureElevatedHelper starts the helper through UAC (when needed) and waits
// for its authenticated pipe connection.
func ensureElevatedHelper() (*helperClient, error) {
	helperMu.Lock()
	defer helperMu.Unlock()
	if activeHelper != nil {
		return activeHelper, nil
	}
	var nb [12]byte
	if _, err := rand.Read(nb[:]); err != nil {
		return nil, err
	}
	var tb [32]byte
	if _, err := rand.Read(tb[:]); err != nil {
		return nil, err
	}
	pipeName := "nekogo-helper-" + hex.EncodeToString(nb[:])
	token := hex.EncodeToString(tb[:])
	audit := ""
	if auditFn != nil {
		audit = auditFn()
	}
	h, err := listenPipe(pipeName)
	if err != nil {
		return nil, err
	}
	args := []string{helperFlag, helperPipeFlag, pipeName, helperTokenFlag, token, helperAuditFlag, audit}
	if err := helperLaunchFn(args); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("start elevated helper: %w", err)
	}
	type acceptResult struct {
		handle windows.Handle
		err    error
	}
	ch := make(chan acceptResult, 1)
	go func() {
		ah, err := acceptPipe(h)
		ch <- acceptResult{ah, err}
	}()
	var ah windows.Handle
	select {
	case r := <-ch:
		if r.err != nil {
			_ = windows.CloseHandle(h)
			return nil, fmt.Errorf("elevated helper pipe: %w", r.err)
		}
		ah = r.handle
	case <-time.After(90 * time.Second):
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("timed out waiting for the elevated helper (approve the UAC prompt)")
	}
	// acceptPipe returns the same server handle now connected to the helper.
	clientFile := pipeFile(ah)
	conn := newLineConn(clientFile)
	cli := newHelperClient(conn)
	resp, err := cli.call(helperRequest{Op: "hello", Token: token})
	if err != nil {
		_ = cli.conn.Close()
		return nil, fmt.Errorf("elevated helper handshake: %w", err)
	}
	if !resp.OK {
		_ = cli.conn.Close()
		return nil, fmt.Errorf("elevated helper handshake: %s", resp.Error)
	}
	cli.pid = resp.PID
	activeHelper = cli
	helperClosed = false
	return cli, nil
}

// auditFn is set by the App wiring so the helper writes to the same audit log.
var auditFn func() string
