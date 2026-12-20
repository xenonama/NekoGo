//go:build windows

package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"nekogo/controlproto"
)

// readJSONLine reads one newline-delimited JSON value with a timeout so a
// broken transport fails the test instead of hanging the suite.
func readJSONLine[T any](t *testing.T, rd *bufio.Reader) T {
	t.Helper()
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := rd.ReadBytes('\n')
		ch <- result{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil && len(r.line) == 0 {
			t.Fatalf("read line: %v", r.err)
		}
		var v T
		if err := json.Unmarshal(r.line, &v); err != nil {
			t.Fatalf("decode %q: %v", string(r.line), err)
		}
		return v
	case <-time.After(5 * time.Second):
		var zero T
		t.Fatal("timed out waiting for response line")
		return zero
	}
}

// Feature 44: the elevated helper must refuse every operation until a hello
// with the per-launch token succeeds, and accepts the right token once.
func TestHelperServerRequiresAuthentication(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	rd := bufio.NewReader(pr)
	s := &helperServer{
		conn:  newLineConn(pw),
		kids:  map[int]*helperChild{},
		token: "0123456789abcdef",
		audit: filepath.Join(t.TempDir(), "helper-audit.jsonl"),
	}

	// A spawn before any handshake must not start a child.
	s.handleRequest(helperRequest{ID: 1, Op: "spawn", Exe: "cmd.exe", Args: []string{"/c", "echo", "nope"}})
	resp := readJSONLine[helperResponse](t, rd)
	if resp.OK || !strings.Contains(resp.Error, "not authenticated") {
		t.Fatalf("unauthenticated spawn response = %+v", resp)
	}
	if len(s.kids) != 0 {
		t.Fatalf("unauthenticated spawn created children: %d", len(s.kids))
	}

	// Firewall operations are refused as well.
	s.handleRequest(helperRequest{ID: 2, Op: "killswitch_enable"})
	resp = readJSONLine[helperResponse](t, rd)
	if resp.OK || !strings.Contains(resp.Error, "not authenticated") {
		t.Fatalf("unauthenticated killswitch response = %+v", resp)
	}

	// Wrong token is rejected and does not authenticate the session.
	s.handleRequest(helperRequest{ID: 3, Op: "hello", Token: "wrong"})
	resp = readJSONLine[helperResponse](t, rd)
	if resp.OK || s.authed {
		t.Fatalf("wrong-token hello response = %+v, authed=%v", resp, s.authed)
	}
	s.handleRequest(helperRequest{ID: 4, Op: "ping"})
	resp = readJSONLine[helperResponse](t, rd)
	if resp.OK || !strings.Contains(resp.Error, "not authenticated") {
		t.Fatalf("ping after failed hello = %+v", resp)
	}

	// Correct token authenticates and reports the helper PID.
	s.handleRequest(helperRequest{ID: 5, Op: "hello", Token: "0123456789abcdef"})
	resp = readJSONLine[helperResponse](t, rd)
	if !resp.OK || resp.PID != os.Getpid() || !s.authed {
		t.Fatalf("hello response = %+v, authed=%v", resp, s.authed)
	}
	s.handleRequest(helperRequest{ID: 6, Op: "ping"})
	resp = readJSONLine[helperResponse](t, rd)
	if !resp.OK {
		t.Fatalf("authenticated ping = %+v", resp)
	}

	// The hello was audited, and the audit is newest-first.
	entries := readAuditFile(s.audit, 10)
	if len(entries) == 0 || entries[0].Action != "hello" || !entries[0].OK {
		t.Fatalf("helper audit = %+v", entries)
	}
}

// Feature 44: the real helper entry point and client talk over the
// authenticated named pipe: handshake, spawn with captured output, exit.
func TestHelperPipeEndToEnd(t *testing.T) {
	t.Setenv("NEKOGO_HELPER_MODE", "")
	var nb [8]byte
	if _, err := rand.Read(nb[:]); err != nil {
		t.Fatal(err)
	}
	name := "nekogo-test-helper-" + hex.EncodeToString(nb[:])
	token := "helper-token-0123456789abcdef"
	audit := filepath.Join(t.TempDir(), "helper-audit.jsonl")

	h, err := listenPipe(name)
	if err != nil {
		t.Fatalf("listenPipe: %v", err)
	}
	accepted := make(chan struct {
		h   windows.Handle
		err error
	}, 1)
	go func() {
		ah, err := acceptPipe(h)
		accepted <- struct {
			h   windows.Handle
			err error
		}{ah, err}
	}()
	helperErr := make(chan error, 1)
	go func() {
		handled, err := runElevatedHelperIfRequested([]string{
			helperFlag, helperPipeFlag, name, helperTokenFlag, token, helperAuditFlag, audit,
		})
		if err == nil && !handled {
			err = os.ErrInvalid
		}
		helperErr <- err
	}()
	var ah windows.Handle
	select {
	case r := <-accepted:
		if r.err != nil {
			t.Fatalf("acceptPipe: %v", r.err)
		}
		ah = r.h
	case <-time.After(5 * time.Second):
		t.Fatal("timed out accepting helper connection")
	}
	cli := newHelperClient(newLineConn(pipeFile(ah)))
	defer cli.conn.Close()

	resp, err := cli.call(helperRequest{Op: "hello", Token: token})
	if err != nil || !resp.OK || resp.PID != os.Getpid() {
		t.Fatalf("hello: resp=%+v err=%v", resp, err)
	}
	// Spawn a child through the helper and capture its piped stdout.
	proc, _, out, err := cli.spawn(helperSpawnSpec{
		Exe:        os.Getenv("ComSpec"),
		Args:       []string{"/c", "echo helper-ok"},
		StdoutPipe: true,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	output, _ := io.ReadAll(out)
	if werr := proc.Wait(); werr != nil {
		t.Fatalf("spawned child exit: %v", werr)
	}
	if !strings.Contains(string(output), "helper-ok") {
		t.Fatalf("spawned output = %q", string(output))
	}
	if err := cli.conn.Close(); err != nil {
		t.Fatalf("close helper conn: %v", err)
	}
	select {
	case err := <-helperErr:
		if err != nil {
			t.Fatalf("helper entry returned: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper entry did not exit after client disconnected")
	}
	entries := readAuditFile(audit, 20)
	actions := map[string]bool{}
	for _, e := range entries {
		actions[e.Action] = true
	}
	if !actions["hello"] || !actions["spawn"] {
		t.Fatalf("helper audit missing entries: %+v", entries)
	}
}

// Feature 49: the control pipe authenticates every request with the token
// from the config dir and serves ping end-to-end over a real named pipe.
func TestControlServerAuthenticationAndPing(t *testing.T) {
	var nb [8]byte
	if _, err := rand.Read(nb[:]); err != nil {
		t.Fatal(err)
	}
	s := &controlServer{
		app:   &App{},
		name:  "nekogo-test-ctl-" + hex.EncodeToString(nb[:]),
		token: "control-secret-token",
		done:  make(chan struct{}),
	}
	go s.serve()
	defer s.Close()

	send := func(req controlproto.Request) controlproto.Response {
		t.Helper()
		conn, err := controlproto.Dial(s.name, 3*time.Second)
		if err != nil {
			t.Fatalf("dial control pipe: %v", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		raw, _ := json.Marshal(req)
		if _, err := conn.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write request: %v", err)
		}
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil && len(line) == 0 {
			t.Fatalf("read response: %v", err)
		}
		var resp controlproto.Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatalf("decode response %q: %v", string(line), err)
		}
		return resp
	}

	if resp := send(controlproto.Request{Token: "wrong", Cmd: "ping"}); resp.OK || !strings.Contains(resp.Error, "authentication failed") {
		t.Fatalf("wrong-token ping = %+v", resp)
	}
	if resp := send(controlproto.Request{Token: "", Cmd: "status"}); resp.OK || !strings.Contains(resp.Error, "authentication failed") {
		t.Fatalf("empty-token status = %+v", resp)
	}
	resp := send(controlproto.Request{Token: "control-secret-token", Cmd: "ping"})
	if !resp.OK || !strings.Contains(string(resp.Result), `"pong":true`) {
		t.Fatalf("ping = %+v result=%s", resp, resp.Result)
	}
	// Authenticated unknown command reports the usage error.
	resp = send(controlproto.Request{Token: "control-secret-token", Cmd: "bogus"})
	if resp.OK || !strings.Contains(resp.Error, "unknown command") {
		t.Fatalf("unknown command = %+v", resp)
	}

	// PipeName is stable, per-user derived and inside the control namespace.
	name, err := controlproto.PipeName()
	if err != nil {
		t.Fatalf("PipeName: %v", err)
	}
	if !strings.HasPrefix(name, controlproto.PipePrefix) || len(name) <= len(controlproto.PipePrefix) {
		t.Fatalf("PipeName = %q", name)
	}
	again, err := controlproto.PipeName()
	if err != nil || again != name {
		t.Fatalf("PipeName not stable: %q vs %q (%v)", name, again, err)
	}
}

// lineConn must tolerate a bare newline (empty line) instead of panicking on
// the trailing-CR check.
func TestLineConnEmptyLine(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if _, err := pw.Write([]byte("\n\nhello\r\n")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	c := newLineConn(pr)
	line, err := c.ReadLine()
	if err != nil || len(line) != 0 {
		t.Fatalf("first line = %q, err=%v", line, err)
	}
	line, err = c.ReadLine()
	if err != nil || len(line) != 0 {
		t.Fatalf("second line = %q, err=%v", line, err)
	}
	line, err = c.ReadLine()
	if err != nil || string(line) != "hello" {
		t.Fatalf("third line = %q, err=%v", line, err)
	}
}
