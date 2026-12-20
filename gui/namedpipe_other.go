//go:build !windows

package main

import (
	"fmt"
	"time"
)

type lineConn struct{}

func newLineConn(f any) *lineConn             { return &lineConn{} }
func (c *lineConn) WriteLine(p []byte) error  { return fmt.Errorf("named pipes are Windows-only") }
func (c *lineConn) ReadLine() ([]byte, error) { return nil, fmt.Errorf("named pipes are Windows-only") }
func (c *lineConn) Close() error              { return nil }

func dialPipe(name string, timeout time.Duration) (uintptr, error) {
	return 0, fmt.Errorf("named pipes are Windows-only")
}
