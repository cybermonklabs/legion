// Package apirecord observes the quality report's GitHub API requests through the job's
// recorder CLI. It does not replace the real transport, read bodies, or change requests,
// responses or transport errors. Credentials reach the recorder only on standard input.
// Each observer process runs under the request's context: a caller's cancellation or deadline
// ends an observer that waits (for the job's recorder lock, say), so the request is bounded as
// it is without the recorder. If cancellation prevents a terminal observation, the start stays
// unanswered for the job's close to count.
package apirecord

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type transport struct{ base http.RoundTripper }

type startDescriptor struct {
	Method        string `json:"method"`
	URL           string `json:"url"`
	Client        string `json:"client"`
	Authorization string `json:"authorization"`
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
	ResponseAt string      `json:"responseAt"`
}

// New wraps base, or http.DefaultTransport when base is nil. Before the recorder is ready,
// and for every non-API host, requests pass directly to base without starting a process.
func New(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{base: base}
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
	seq := observe(ctx, dir, startDescriptor{
		Method: req.Method, URL: req.URL.String(), Client: "go",
		Authorization: req.Header.Get("Authorization"),
	}, "start")
	_, parseErr := strconv.ParseUint(seq, 10, 64)
	// A failed observation never changes whether the real request is sent.
	resp, err := t.base.RoundTrip(req)
	if parseErr != nil {
		return resp, err
	}
	if err != nil || resp == nil {
		observe(ctx, dir, nil, "error", "--seq", seq)
	} else {
		observe(ctx, dir, responseDescriptor{
			Status: resp.StatusCode, ResponseAt: time.Now().UTC().Format(time.RFC3339Nano),
			Headers: rateHeaders{
				Resource: resp.Header.Get("X-RateLimit-Resource"), Limit: resp.Header.Get("X-RateLimit-Limit"),
				Remaining: resp.Header.Get("X-RateLimit-Remaining"), Used: resp.Header.Get("X-RateLimit-Used"),
				Reset: resp.Header.Get("X-RateLimit-Reset"),
			},
		}, "response", "--seq", seq)
	}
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
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "node"), append([]string{filepath.Join(dir, "recorder.cjs")}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	if err != nil {
		// Never print a descriptor, a credential, an upstream error or a process's argv.
		_, _ = os.Stderr.WriteString("::warning::API recorder: client_observation_failed\n")
		return ""
	}
	return strings.TrimSpace(string(output))
}
