//go:build windows

package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Minimal byte-mode named pipe transport shared by the elevated helper
// (feature 44) and the local control socket (feature 49). Each pipe is
// restricted to the current user and SYSTEM through an explicit DACL; callers
// add their own token authentication on top.

// fileFlagOverlapped is FILE_FLAG_OVERLAPPED. Named-pipe handles are opened
// for overlapped I/O so Go's runtime poller can drive concurrent ReadFile and
// WriteFile on one duplex handle. Without it, Windows serializes synchronous
// I/O per file object and a pending read blocks the peer-direction write
// (which deadlocks the helper request/response protocol).
const fileFlagOverlapped = 0x40000000

func pipeSecurityAttributes() (*windows.SecurityAttributes, error) {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	sid := user.User.Sid.String()
	sddl := fmt.Sprintf("D:P(A;;GA;;;%s)(A;;GA;;;SY)", sid)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("pipe security descriptor: %w", err)
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	return sa, nil
}

// listenPipe creates the first server instance of \\.\pipe\<name>.
func listenPipe(name string) (windows.Handle, error) {
	sa, err := pipeSecurityAttributes()
	if err != nil {
		return 0, err
	}
	fullName, err := windows.UTF16PtrFromString(`\\.\pipe\` + name)
	if err != nil {
		return 0, err
	}
	const (
		pipeAccessDuplex  = 0x00000003
		pipeTypeByte      = 0x00000000
		pipeReadmodeByte  = 0x00000000
		pipeWait          = 0x00000000
		pipeRejectRemote  = 0x00000008
		fileFlagFirstInst = 0x00080000
		pipeUnlimited     = 255
	)
	h, err := windows.CreateNamedPipe(
		fullName,
		pipeAccessDuplex|fileFlagFirstInst|fileFlagOverlapped,
		pipeTypeByte|pipeReadmodeByte|pipeWait|pipeRejectRemote,
		pipeUnlimited,
		64*1024,
		64*1024,
		0,
		sa,
	)
	if err != nil {
		return 0, fmt.Errorf("create named pipe %s: %w", name, err)
	}
	return h, nil
}

// acceptPipe waits for one client. Close the listener handle from another
// goroutine to unblock it on timeout.
func acceptPipe(h windows.Handle) (windows.Handle, error) {
	err := windows.ConnectNamedPipe(h, nil)
	if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) && !errors.Is(err, windows.ERROR_NO_DATA) {
		return 0, err
	}
	return h, nil
}

// dialPipe connects to an existing pipe, retrying briefly while the server
// instance comes up.
func dialPipe(name string, timeout time.Duration) (windows.Handle, error) {
	fullName, err := windows.UTF16PtrFromString(`\\.\pipe\` + name)
	if err != nil {
		return 0, err
	}
	deadline := time.Now().Add(timeout)
	for {
		h, err := windows.CreateFile(
			fullName,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0,
			nil,
			windows.OPEN_EXISTING,
			fileFlagOverlapped,
			0,
		)
		if err == nil {
			return h, nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("dial pipe %s: %w", name, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func pipeFile(h windows.Handle) *os.File {
	return os.NewFile(uintptr(h), "nekogo-pipe")
}

// lineConn is a newline-delimited JSON channel over a pipe or socket.
type lineConn struct {
	f     *os.File
	r     *bufio.Reader
	wmu   sync.Mutex
	cmu   sync.Mutex
	close bool
}

func newLineConn(f *os.File) *lineConn {
	return &lineConn{f: f, r: bufio.NewReaderSize(f, 64*1024)}
}

func (c *lineConn) WriteLine(p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if len(p) == 0 || p[len(p)-1] != '\n' {
		p = append(append([]byte(nil), p...), '\n')
	}
	for len(p) > 0 {
		n, err := c.f.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *lineConn) ReadLine() ([]byte, error) {
	line, err := c.r.ReadBytes('\n')
	if len(line) > 0 {
		if line[len(line)-1] == '\n' {
			line = line[:len(line)-1]
		}
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		return line, nil
	}
	return nil, err
}

func (c *lineConn) Close() error {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	if c.close {
		return nil
	}
	c.close = true
	if c.f != nil {
		return c.f.Close()
	}
	return nil
}
