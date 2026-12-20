//go:build windows

package controlproto

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// PipeName derives the per-user control pipe name from the current logon
// SID. The server also restricts the pipe DACL to that SID + SYSTEM.
func PipeName() (string, error) {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(user.User.Sid.String()))
	return PipePrefix + hex.EncodeToString(sum[:6]), nil
}

// Dial connects to the control pipe, retrying briefly while the server
// creates its next listener instance.
func Dial(name string, timeout time.Duration) (*os.File, error) {
	full, err := windows.UTF16PtrFromString(`\\.\pipe\` + name)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		// FILE_FLAG_OVERLAPPED: the handle is wrapped in os.NewFile so Go's
		// runtime poller drives concurrent I/O on the duplex pipe.
		h, err := windows.CreateFile(
			full,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0, nil, windows.OPEN_EXISTING, 0x40000000, 0,
		)
		if err == nil {
			return os.NewFile(uintptr(h), "nekogo-control"), nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("dial control pipe %s: %w", name, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
