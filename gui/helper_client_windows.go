//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

// helperProc is the GUI-side handle of a child process spawned by the
// elevated helper. Output arrives as base64 frames over the authenticated
// named pipe and is forwarded to the configured io.Writer or pipe.
type helperProc struct {
	cli    *helperClient
	pid    int
	exitCh chan error
	once   sync.Once

	mu         sync.Mutex
	stdout     io.Writer
	stderr     io.Writer
	stdoutPipe *io.PipeWriter
	stderrPipe *io.PipeWriter
	stdoutQ    chan []byte
	stderrQ    chan []byte
}

func newHelperProc(cli *helperClient, pid int) *helperProc {
	return &helperProc{cli: cli, pid: pid, exitCh: make(chan error, 1)}
}

func pumpHelperPipe(q chan []byte, pw *io.PipeWriter) {
	for chunk := range q {
		if _, err := pw.Write(chunk); err != nil {
			for range q {
			}
			_ = pw.Close()
			return
		}
	}
	_ = pw.Close()
}

func (p *helperProc) deliver(stream string, chunk []byte) {
	p.mu.Lock()
	var w io.Writer
	var q chan []byte
	if stream == "stderr" {
		w, q = p.stderr, p.stderrQ
	} else {
		w, q = p.stdout, p.stdoutQ
	}
	p.mu.Unlock()
	if q != nil {
		cp := append([]byte(nil), chunk...)
		q <- cp
		return
	}
	if w != nil {
		_, _ = w.Write(chunk)
	}
}

func (p *helperProc) finish(err error) {
	p.once.Do(func() {
		p.exitCh <- err
		p.mu.Lock()
		for _, q := range []chan []byte{p.stdoutQ, p.stderrQ} {
			if q != nil {
				close(q)
			}
		}
		p.stdoutQ, p.stderrQ = nil, nil
		p.mu.Unlock()
	})
}

func (p *helperProc) Wait() error { return <-p.exitCh }

// Kill asks the helper to terminate the child and waits briefly for the
// exit acknowledgement so the caller can rely on the process being gone.
func (p *helperProc) Kill() error {
	if p == nil {
		return nil
	}
	resp, err := p.cli.call(helperRequest{Op: "kill", PID: p.pid})
	if err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

type helperClient struct {
	conn *lineConn
	pid  int

	wmu     sync.Mutex
	mu      sync.Mutex
	nextID  int
	pending map[int]chan helperResponse
	procs   map[int]*helperProc
	early   map[int][]helperResponse
	closed  bool
	done    chan struct{}
}

func newHelperClient(conn *lineConn) *helperClient {
	c := &helperClient{
		conn:    conn,
		pending: map[int]chan helperResponse{},
		procs:   map[int]*helperProc{},
		early:   map[int][]helperResponse{},
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *helperClient) readLoop() {
	defer func() {
		c.mu.Lock()
		c.closed = true
		pending := c.pending
		c.pending = map[int]chan helperResponse{}
		procs := c.procs
		c.procs = map[int]*helperProc{}
		c.mu.Unlock()
		close(c.done)
		for _, ch := range pending {
			close(ch)
		}
		for _, p := range procs {
			p.finish(errors.New("elevated helper connection closed"))
		}
		_ = c.conn.Close()
		helperMu.Lock()
		if activeHelper == c {
			activeHelper = nil
			helperClosed = true
		}
		helperMu.Unlock()
	}()
	for {
		line, err := c.conn.ReadLine()
		if err != nil {
			return
		}
		if len(line) == 0 {
			continue
		}
		var resp helperResponse
		if json.Unmarshal(line, &resp) != nil {
			continue
		}
		switch resp.Event {
		case "out", "exit":
			c.mu.Lock()
			p := c.procs[resp.PID]
			if p == nil {
				c.early[resp.PID] = append(c.early[resp.PID], resp)
				c.mu.Unlock()
				continue
			}
			if resp.Event == "exit" {
				delete(c.procs, resp.PID)
			}
			c.mu.Unlock()
			c.deliverEvent(p, resp)
		default:
			c.mu.Lock()
			ch := c.pending[resp.ID]
			delete(c.pending, resp.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- resp
			}
		}
	}
}

func (c *helperClient) deliverEvent(p *helperProc, ev helperResponse) {
	switch ev.Event {
	case "out":
		raw, err := base64.StdEncoding.DecodeString(ev.Data)
		if err == nil {
			p.deliver(ev.Stream, raw)
		}
	case "exit":
		var err error
		if ev.Error != "" {
			err = errors.New(ev.Error)
		}
		p.finish(err)
	}
}

func (c *helperClient) call(req helperRequest) (helperResponse, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return helperResponse{}, errors.New("elevated helper is not connected")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan helperResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	req.ID = id
	raw, err := json.Marshal(req)
	if err != nil {
		return helperResponse{}, err
	}
	c.wmu.Lock()
	err = c.conn.WriteLine(raw)
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return helperResponse{}, err
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return helperResponse{}, errors.New("elevated helper connection closed")
		}
		return resp, nil
	case <-time.After(30 * time.Second):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return helperResponse{}, fmt.Errorf("elevated helper timed out on %s", req.Op)
	}
}

func (c *helperClient) writeAsync(req helperRequest) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	err = c.conn.WriteLine(raw)
	c.wmu.Unlock()
	return err
}

// spawn asks the elevated helper to start a child and returns the process
// handle plus stdin/stdout pipe endpoints requested by the spec.
func (c *helperClient) spawn(spec helperSpawnSpec) (*helperProc, *helperStdin, io.ReadCloser, error) {
	// Register the proc potential queues before the request is sent so early
	// output frames are never lost.
	respCh := make(chan helperResponse, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, nil, nil, errors.New("elevated helper is not connected")
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = respCh
	c.mu.Unlock()
	req := helperRequest{
		ID:     id,
		Op:     "spawn",
		Exe:    spec.Exe,
		Args:   spec.Args,
		Dir:    spec.Dir,
		Env:    spec.Env,
		Stdin:  spec.WantStdin,
		Stdout: spec.Stdout != nil || spec.StdoutPipe,
		Stderr: spec.Stderr != nil,
	}
	raw, err := json.Marshal(req)
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, nil, nil, err
	}
	c.wmu.Lock()
	err = c.conn.WriteLine(raw)
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, nil, nil, err
	}
	var resp helperResponse
	select {
	case r, ok := <-respCh:
		if !ok {
			return nil, nil, nil, errors.New("elevated helper connection closed")
		}
		resp = r
	case <-time.After(30 * time.Second):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, nil, nil, errors.New("elevated helper timed out on spawn")
	}
	if !resp.OK || resp.PID == 0 {
		return nil, nil, nil, fmt.Errorf("elevated helper spawn failed: %s", resp.Error)
	}
	p := newHelperProc(c, resp.PID)
	p.stdout = spec.Stdout
	p.stderr = spec.Stderr
	var outReader io.ReadCloser
	if spec.StdoutPipe {
		pr, pw := io.Pipe()
		p.stdoutPipe = pw
		p.stdoutQ = make(chan []byte, 256)
		go pumpHelperPipe(p.stdoutQ, pw)
		outReader = pr
	}
	if spec.Stderr != nil {
		// stderr is written directly by deliver; no queue needed.
	}
	c.mu.Lock()
	c.procs[resp.PID] = p
	early := c.early[resp.PID]
	delete(c.early, resp.PID)
	c.mu.Unlock()
	for _, ev := range early {
		c.deliverEvent(p, ev)
	}
	var stdin *helperStdin
	if spec.WantStdin {
		stdin = &helperStdin{cli: c, pid: p.pid}
	}
	return p, stdin, outReader, nil
}

// helperStdin is the io.WriteCloser handed to managers for a helper-spawned
// child's stdin (the spoof engine's stop command).
type helperStdin struct {
	cli    *helperClient
	pid    int
	mu     sync.Mutex
	closed bool
}

func (s *helperStdin) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, io.ErrClosedPipe
	}
	if err := s.cli.writeAsync(helperRequest{
		Op:   "stdin",
		PID:  s.pid,
		Data: base64.StdEncoding.EncodeToString(p),
	}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *helperStdin) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	_ = s.cli.writeAsync(helperRequest{Op: "stdin_eof", PID: s.pid})
	return nil
}

// killSwitchOp runs one kill-switch operation in the elevated helper.
func (c *helperClient) killSwitchOp(op, statePath, auditPath string, exes []string) (json.RawMessage, error) {
	resp, err := c.call(helperRequest{Op: op, StatePath: statePath, AuditPath: auditPath, EngineExes: exes})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New(resp.Error)
	}
	return resp.Result, nil
}

func helperAvailable() bool {
	helperMu.Lock()
	defer helperMu.Unlock()
	return activeHelper != nil && !helperClosed
}

// helperCmdProcs maps a synthetic *exec.Cmd (identity token) to the child
// spawned by the elevated helper. Managers keep using *exec.Cmd for their
// existing identity/lifecycle checks while kill/wait/PID route here.
var helperCmdProcs sync.Map // map[*exec.Cmd]*helperProc

func registerHelperCmd(cmd *exec.Cmd, p *helperProc) {
	if cmd == nil || p == nil {
		return
	}
	helperCmdProcs.Store(cmd, p)
}

func helperProcFor(cmd *exec.Cmd) *helperProc {
	if cmd == nil {
		return nil
	}
	if v, ok := helperCmdProcs.Load(cmd); ok {
		return v.(*helperProc)
	}
	return nil
}

func killCmd(cmd *exec.Cmd) {
	if p := helperProcFor(cmd); p != nil {
		_ = p.Kill()
		return
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func waitCmd(cmd *exec.Cmd) error {
	if p := helperProcFor(cmd); p != nil {
		err := p.Wait()
		helperCmdProcs.Delete(cmd)
		return err
	}
	return cmd.Wait()
}

func cmdPID(cmd *exec.Cmd) int {
	if p := helperProcFor(cmd); p != nil {
		return p.pid
	}
	if cmd != nil && cmd.Process != nil {
		return cmd.Process.Pid
	}
	return 0
}

func cmdAlive(cmd *exec.Cmd) bool {
	if cmd == nil {
		return false
	}
	return cmd.Process != nil || helperProcFor(cmd) != nil
}

func currentHelper() *helperClient {
	helperMu.Lock()
	defer helperMu.Unlock()
	return activeHelper
}
