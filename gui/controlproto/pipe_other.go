//go:build !windows

package controlproto

import (
	"errors"
	"os"
	"time"
)

func PipeName() (string, error) {
	return "", errors.New("control socket is only available on Windows")
}

func Dial(name string, timeout time.Duration) (*os.File, error) {
	return nil, errors.New("control socket is only available on Windows")
}
