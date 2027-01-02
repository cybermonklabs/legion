// Package dispatchdaemon runs Dispatch commands that write to the Legion daemon with a process proof.
package dispatchdaemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
)

// Client runs daemon commands. Set DispatchURL, Dispatch and CheckOperation for named plan lookups.
// Getenv and Clock default to the process environment and wall clock. Files is needed for file flags.
type Client struct {
	Getenv         func(string) string
	Clock          Clock
	UserAgent      string
	DispatchURL    string
	Dispatch       Doer
	CheckOperation func(method, pathTemplate string, queryKeys ...string) error
	Files          FileReader
}

// Error gives the command's exit status and the problem to print on stderr.
type Error struct {
	ExitCode     int
	Code, Detail string
}

func (e *Error) Error() string { return e.Code + ": " + e.Detail }

func usage(code, format string, args ...any) *Error {
	return &Error{ExitCode: 2, Code: code, Detail: fmt.Sprintf(format, args...)}
}

func failure(code, format string, args ...any) *Error {
	return &Error{ExitCode: 1, Code: code, Detail: fmt.Sprintf(format, args...)}
}

func (c Client) getenv(name string) string {
	if c.Getenv == nil {
		return os.Getenv(name)
	}
	return c.Getenv(name)
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (c Client) clock() Clock {
	if c.Clock == nil {
		return wallClock{}
	}
	return c.Clock
}

func preview(path string, body any) (json.RawMessage, error) {
	return json.Marshal(struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Body   any    `json:"body"`
	}{http.MethodPost, path, body})
}
