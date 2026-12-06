// Package apirecord observes a tools program's GitHub API requests through the job's
// recorder CLI. It does not replace the real transport, read bodies, or change requests,
// responses or transport errors. The request's Authorization value goes to the recorder on
// standard input, never in argv. The child otherwise inherits the caller's environment.
// Each observer process runs under the request's context: a caller's cancellation or deadline
// ends an observer that waits (for the job's recorder lock, say), so the request is bounded as
// it is without the recorder. If cancellation prevents a terminal observation, the start stays
// unanswered for the job's close to count.
//
// The transport reads CLOCK_MONOTONIC itself, the clock Node's process.hrtime.bigint() reads,
// just before each API request and again when the inner transport returns the answer's headers,
// and hands each reading to the recorder (start --mono-ns, response --mono-ns), which maps it
// through the job's one clock anchor; it takes no anchor sample of its own. Its wall readings at
// the same two moments serve only a job with no anchor, whose offsets stay null.
package apirecord

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type transport struct{ base http.RoundTripper }

type startDescriptor struct {
	Method        string `json:"method"`
	URL           string `json:"url"`
	Client        string `json:"client"`
	Authorization string `json:"authorization"`
	StartedAt     string `json:"started_at"`
}

type rateHeaders struct {
	Resource  string `json:"x-ratelimit-resource,omitempty"`
	Limit     string `json:"x-ratelimit-limit,omitempty"`
	Remaining string `json:"x-ratelimit-remaining,omitempty"`
	Used      string `json:"x-ratelimit-used,omitempty"`
	Reset     string `json:"x-ratelimit-reset,omitempty"`
}

type responseDescriptor struct {
	Status     int         `json:"status"`
	Headers    rateHeaders `json:"headers"`
	ResponseAt string      `json:"response_at"`
}

// New wraps base, or http.DefaultTransport when base is nil. Before the recorder is ready,
// and for every non-API host, requests pass directly to base without starting a process.
func New(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{base: base}
}

// event is one reading of an event: CLOCK_MONOTONIC in integer nanoseconds, and the wall time.
type event struct {
	mono string
	wall string
}

func now() event {
	var ts unix.Timespec
	mono := ""
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) == nil {
		mono = strconv.FormatInt(ts.Nano(), 10)
	}
	return event{mono: mono, wall: time.Now().UTC().Format(time.RFC3339Nano)}
}

// args is the recorder command with the event's monotonic reading, where the clock answered.
func (e event) args(command ...string) []string {
	if e.mono == "" {
		return command
	}
	return append(command, "--mono-ns", e.mono)
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	if host != "api.github.com" && host != "uploads.github.com" {
		return t.base.RoundTrip(req)
	}
	temp := os.Getenv("RUNNER_TEMP")
	if temp == "" {
		return t.base.RoundTrip(req)
	}
	dir := filepath.Join(temp, "api-record")
	if _, err := os.Stat(filepath.Join(dir, "ready")); err != nil {
		return t.base.RoundTrip(req)
	}
	ctx := req.Context()
	start := func() string {
		started := now()
		seq := observe(ctx, dir, startDescriptor{
			Method: req.Method, URL: req.URL.String(), Client: "go",
			Authorization: req.Header.Get("Authorization"), StartedAt: started.wall,
		}, started.args("start")...)
		if _, err := strconv.ParseUint(seq, 10, 64); err != nil {
			return ""
		}
		return seq
	}
	seq := start()
	var mu sync.Mutex
	gotConn := false
	// net/http calls GotConn before each HTTP/1 write and on every HTTP/2 replay,
	// including REFUSED_STREAM. A second connection/stream means the earlier attempt
	// failed without a response. Publish that unknown charge and the next start before
	// the retry can send. A pre-write failure can leave a conservative unknown attempt;
	// neither a connection nor a start is proof that GitHub received the request.
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		mu.Lock()
		defer mu.Unlock()
		if gotConn {
			if seq != "" {
				observe(ctx, dir, nil, "error", "--seq", seq)
			}
			seq = start()
		}
		gotConn = true
	}}
	traced := req.WithContext(httptrace.WithClientTrace(ctx, trace))
	// WithClientTrace composes the caller's hooks. A failed observation changes neither
	// retries nor the transport's response or error; only the derived context is added.
	resp, err := t.base.RoundTrip(traced)
	arrived := now()
	if resp != nil && resp.Request == traced {
		resp.Request = req
	}
	mu.Lock()
	defer mu.Unlock()
	if seq == "" {
		return resp, err
	}
	if err != nil || resp == nil {
		observe(ctx, dir, nil, "error", "--seq", seq)
		return resp, err
	}
	// The base transport returns once the answer's headers have come: this is their arrival.
	observe(ctx, dir, responseDescriptor{
		Status: resp.StatusCode, ResponseAt: arrived.wall,
		Headers: rateHeaders{
			Resource: resp.Header.Get("X-RateLimit-Resource"), Limit: resp.Header.Get("X-RateLimit-Limit"),
			Remaining: resp.Header.Get("X-RateLimit-Remaining"), Used: resp.Header.Get("X-RateLimit-Used"),
			Reset: resp.Header.Get("X-RateLimit-Reset"),
		},
	}, arrived.args("response", "--seq", seq)...)
	return resp, err
}

func observe(ctx context.Context, dir string, descriptor any, args ...string) string {
	var input []byte
	if descriptor != nil {
		var err error
		input, err = json.Marshal(descriptor)
		if err != nil {
			return ""
		}
	}
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "node"), append([]string{filepath.Join(dir, "cli.cjs")}, args...)...)
	if descriptor != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	cmd.Stderr = os.Stderr
	var output []byte
	var err error
	if len(args) > 0 && args[0] == "start" {
		output, err = cmd.Output()
	} else {
		err = cmd.Run()
	}
	if err != nil {
		// Never print a descriptor, a credential, an upstream error or a process's argv.
		_, _ = os.Stderr.WriteString("::warning::API recorder: client_observation_failed\n")
		return ""
	}
	return strings.TrimSpace(string(output))
}
