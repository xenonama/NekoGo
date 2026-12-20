package controlproto

import "encoding/json"

// Request is one authenticated control-socket command (feature 49).
type Request struct {
	Token string `json:"token"`
	Cmd   string `json:"cmd"`
	Arg   string `json:"arg,omitempty"`
	JSON  bool   `json:"json,omitempty"`
}

// Response is the single reply line for a Request.
type Response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

const (
	PipePrefix  = "nekogo-control-"
	TokenFile   = "control-token"
	MaxLineSize = 1 << 20
)
