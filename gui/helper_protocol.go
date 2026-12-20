package main

// Wire protocol for the elevated helper (feature 44). Requests and responses
// are newline-delimited JSON on an authenticated named pipe.

import (
	"encoding/json"
	"io"
)

// helperSpawnSpec describes a child the elevated helper should start.
type helperSpawnSpec struct {
	Exe        string
	Args       []string
	Dir        string
	Env        []string
	WantStdin  bool
	Stdout     io.Writer
	Stderr     io.Writer
	StdoutPipe bool
}

const (
	helperFlag       = "--elevated-helper"
	helperPipeFlag   = "--helper-pipe"
	helperTokenFlag  = "--helper-token"
	helperAuditFlag  = "--helper-audit"
	helperAuditLimit = 1 << 20
)

type helperRequest struct {
	ID int    `json:"id,omitempty"`
	Op string `json:"op"`

	Token  string   `json:"token,omitempty"`
	Exe    string   `json:"exe,omitempty"`
	Args   []string `json:"args,omitempty"`
	Dir    string   `json:"dir,omitempty"`
	Env    []string `json:"env,omitempty"`
	Stdin  bool     `json:"stdin,omitempty"`
	Stdout bool     `json:"stdout,omitempty"`
	Stderr bool     `json:"stderr,omitempty"`
	PID    int      `json:"pid,omitempty"`
	Data   string   `json:"data,omitempty"` // base64 chunk for stdin

	StatePath  string   `json:"statePath,omitempty"`
	AuditPath  string   `json:"auditPath,omitempty"`
	EngineExes []string `json:"engineExes,omitempty"`
}

type helperResponse struct {
	ID     int             `json:"id,omitempty"`
	Event  string          `json:"event,omitempty"` // hello | out | exit
	OK     bool            `json:"ok,omitempty"`
	Error  string          `json:"error,omitempty"`
	Token  string          `json:"token,omitempty"`
	PID    int             `json:"pid,omitempty"`
	Stream string          `json:"stream,omitempty"`
	Data   string          `json:"data,omitempty"` // base64 chunk
	Exit   int             `json:"exit,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}
