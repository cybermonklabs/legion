package agentwire

import "io"

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Reason  string `json:"reason,omitempty"`
}

type Answer struct {
	Error *Error `json:"error,omitempty"`
	Body  []byte `json:"body,omitempty"`
}

func WriteFrame(io.Writer, []byte, int) error { return nil }
