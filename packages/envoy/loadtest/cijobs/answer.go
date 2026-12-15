// Package cijobs reads and preserves the answers used to measure CI jobs.
package cijobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Answer is one saved read. Metadata is filled by the collector; transports fill the call,
// timestamp, response, or failure. Request headers are never part of an answer.
type Answer struct {
	Seq          uint64          `json:"seq"`
	Installation string          `json:"installation"`
	At           time.Time       `json:"at"`
	Call         string          `json:"call"`
	Purpose      string          `json:"purpose"`
	Repo         string          `json:"repo,omitempty"`
	RunID        int64           `json:"run_id,omitempty"`
	Attempt      int             `json:"attempt,omitempty"`
	Page         int             `json:"page,omitempty"`
	RangeFrom    time.Time       `json:"range_from,omitzero"`
	RangeTo      time.Time       `json:"range_to,omitzero"`
	SHA          string          `json:"sha,omitempty"`
	Environment  string          `json:"environment,omitempty"`
	DeploymentID int64           `json:"deployment_id,omitempty"`
	SuiteID      int64           `json:"suite_id,omitempty"`
	Status       int             `json:"status,omitempty"`
	Header       http.Header     `json:"header,omitempty"`
	Body         json.RawMessage `json:"body,omitempty"`
	BodyText     string          `json:"body_text,omitempty"`
	Error        string          `json:"error,omitempty"`
	ErrorKind    FailureKind     `json:"error_kind,omitempty"`
	Proxy        bool            `json:"proxy,omitempty"`
	// RequestFailures records the bounded-retry count including this failed read.
	// Older answers omit it and must replay with their original unbounded-retry behavior.
	RequestFailures int    `json:"request_failures,omitempty"`
	Source          string `json:"source,omitempty"`
}

// EncodeAnswer writes one envelope followed by a newline, for streaming raw parts.
func EncodeAnswer(w io.Writer, a Answer) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	return e.Encode(a)
}

// DecodeAnswer reads one envelope. A caller reading a stream should retain its json.Decoder
// and decode Answer values directly, so its read-ahead is retained between records.
func DecodeAnswer(r io.Reader) (Answer, error) {
	var a Answer
	err := json.NewDecoder(r).Decode(&a)
	return a, err
}

func (a *Answer) setBody(b []byte) {
	if json.Valid(b) {
		a.Body = b
	} else {
		a.BodyText = string(b)
	}
}

// ParseHTTP accepts gh api -i and curl -i output, including an HTTPS proxy's CONNECT
// response and informational responses. It keeps the final response's body bytes intact.
func ParseHTTP(raw []byte) (Answer, error) {
	r := bufio.NewReader(bytes.NewReader(raw))
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return Answer{}, fmt.Errorf("no HTTP response status line")
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
			return Answer{}, fmt.Errorf("no HTTP response status line")
		}
		status, err := strconv.Atoi(fields[1])
		if err != nil || status < 100 || status > 599 {
			return Answer{}, fmt.Errorf("invalid HTTP response status")
		}
		header, err := textproto.NewReader(r).ReadMIMEHeader()
		if err != nil {
			return Answer{}, fmt.Errorf("read HTTP response headers: %w", err)
		}
		if status < 200 || status == 200 && strings.Contains(strings.ToLower(line), "connection established") {
			continue
		}
		b, err := io.ReadAll(r)
		if err != nil {
			return Answer{}, fmt.Errorf("read HTTP response body: %w", err)
		}
		a := Answer{Status: status, Header: http.Header(header)}
		a.setBody(b)
		return a, nil
	}
}

func (a Answer) headerInt(name string) (int, bool) {
	v, e := strconv.Atoi(a.Header.Get(name))
	return v, e == nil && v >= 0
}
func (a Answer) RateLimit() (int, bool) {
	n, ok := a.headerInt("X-RateLimit-Limit")
	return n, ok && n > 0
}
func (a Answer) Remaining() (int, bool) { return a.headerInt("X-RateLimit-Remaining") }
func (a Answer) Reset() (time.Time, bool) {
	n, e := strconv.ParseInt(a.Header.Get("X-RateLimit-Reset"), 10, 64)
	if e != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(n, 0).UTC(), true
}

// RetryAfter accepts both forms specified by HTTP: seconds and an HTTP date.
func (a Answer) RetryAfter(now time.Time) (time.Duration, bool) {
	s := a.Header.Get("Retry-After")
	if n, e := strconv.ParseInt(s, 10, 64); e == nil && n >= 0 && n <= int64((1<<63-1)/time.Second) {
		return time.Duration(n) * time.Second, true
	}
	at, e := http.ParseTime(s)
	if e != nil {
		return 0, false
	}
	return max(at.Sub(now), 0), true
}
func (a Answer) link(rel string) string {
	for _, header := range a.Header.Values("Link") {
		for _, part := range strings.Split(header, ",") {
			chunks := strings.Split(part, ";")
			target := strings.TrimSpace(chunks[0])
			if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
				continue
			}
			for _, attr := range chunks[1:] {
				key, value, ok := strings.Cut(strings.TrimSpace(attr), "=")
				if !ok || key != "rel" {
					continue
				}
				for _, name := range strings.Fields(strings.Trim(value, "\"")) {
					if name == rel {
						return target[1 : len(target)-1]
					}
				}
			}
		}
	}
	return ""
}
func (a Answer) Next() string { return a.link("next") }
func (a Answer) Last() string { return a.link("last") }
