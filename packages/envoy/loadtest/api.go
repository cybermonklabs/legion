package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/nettimeout"
)

type api struct {
	base   string
	token  string
	client *http.Client
	// forms is the client of the issue list's forms (routeForm, callForm): a transport of its own
	// that adds no Accept-Encoding and decodes no answer, so a form sends the encoding its line
	// names, or none, and reads the bytes Dispatch wrote, under issueListTimeout.
	forms *http.Client
}

func newAPI(base, token string, maxIdle int) *api {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConns:        maxIdle,
		MaxIdleConnsPerHost: maxIdle,
		IdleConnTimeout:     90 * time.Second,
	}
	forms := tr.Clone()
	forms.DisableCompression = true
	return &api{base: strings.TrimRight(base, "/"), token: token, client: &http.Client{Transport: tr, Timeout: 30 * time.Second},
		forms: &http.Client{Transport: forms, Timeout: issueListTimeout}}
}

type who struct {
	person string
	token  string
}

type callResult struct {
	status            int
	body              []byte
	code              string
	etag              string
	replayed          bool
	attachment        bool
	start, wrote, end int64
	connWait          time.Duration
	conn              connInfo
	err               error
	connFailure       string
	cut               bool
	bytes             int64
}

type connInfo struct {
	got      bool
	reused   bool
	wasIdle  bool
	idleTime time.Duration
}

// String names the connection for a log line and a record: a request that never got one, a
// connection dialled for it, or one out of the idle pool with how long it had been idle.
func (c connInfo) String() string {
	switch {
	case !c.got:
		return "no connection"
	case !c.reused:
		return "a new connection"
	case !c.wasIdle:
		return "a reused connection that was not idle"
	}
	return "a reused connection idle for " + c.idleTime.Round(time.Millisecond).String()
}

func (r callResult) ok() bool { return r.err == nil && r.status/100 == 2 }

func (r callResult) errorCode() string {
	if r.err != nil || r.status/100 == 2 {
		return ""
	}
	return errorCode(r.body)
}

func (r callResult) landed() bool {
	if r.err != nil {
		return false
	}
	if r.status == http.StatusConflict {
		return errorCode(r.body) == contracts.IdempotencyKeyCommitted
	}
	return r.replayed && r.status/100 == 2 && errorCode(r.body) == contracts.IdempotencyAnswerNotKept
}

func (r callResult) transient() bool {
	return r.err != nil || httpoutage.Is(r.status)
}

func (r callResult) arrival() int64 {
	if r.wrote != 0 {
		return r.wrote
	}
	return r.start
}

var refusalCodes = []string{"OVERLOADED", "DATABASE_BUSY", "REQUEST_TIMEOUT", "EDIT_QUEUE_FULL"}

const (
	connectTimeout  = "connect_timeout"
	connectRefused  = "connect_refused"
	connReset       = "reset"
	responseTimeout = "response_timeout"
)

var connFailureClasses = []string{connectTimeout, connectRefused, connReset, responseTimeout}

func connFailureOf(err, connectErr error, gotConn bool) string {
	if !gotConn {
		switch {
		case errors.Is(connectErr, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNREFUSED):
			return connectRefused
		case isTimeout(connectErr) || isTimeout(err):
			return connectTimeout
		}
		return connReset
	}
	if isTimeout(err) {
		return responseTimeout
	}
	return connReset
}

func isTimeout(err error) bool {
	return nettimeout.InChain(err)
}

func errorCode(body []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Code
}

type refusalSummary struct {
	Codes              map[string]int `json:"codes"`
	OtherNon2xx        int            `json:"other_non_2xx"`
	ConnectionFailures map[string]int `json:"connection_failures"`
	RefusalMs          stat           `json:"refusal_ms"`
}

type refusalTally struct {
	s  refusalSummary
	ms []float64
}

func newRefusalTally() *refusalTally {
	t := &refusalTally{s: refusalSummary{Codes: map[string]int{}, ConnectionFailures: map[string]int{}}}
	for _, c := range refusalCodes {
		t.s.Codes[c] = 0
	}
	for _, c := range connFailureClasses {
		t.s.ConnectionFailures[c] = 0
	}
	return t
}

func (t *refusalTally) add(transport bool, connFailure string, status int, code string, latencyMs float64) {
	switch {
	case transport:
		if connFailure != "" {
			t.s.ConnectionFailures[connFailure]++
		}
	case status/100 != 2:
		if _, ok := t.s.Codes[code]; ok {
			t.s.Codes[code]++
		} else {
			t.s.OtherNon2xx++
		}
		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
			t.ms = append(t.ms, latencyMs)
		}
	}
}

func (t *refusalTally) summary() refusalSummary {
	t.s.RefusalMs = mkStat(t.ms)
	return t.s
}

func (a *api) call(ctx context.Context, method, path string, w who, body any) callResult {
	return a.callKeyed(ctx, method, path, w, body, "")
}

func (a *api) callKeyed(ctx context.Context, method, path string, w who, body any, key string) callResult {
	if body == nil {
		return a.callRawKeyed(ctx, method, path, w, "", nil, key)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return callResult{err: err}
	}
	return a.callRawKeyed(ctx, method, path, w, "application/json", payload, key)
}

func (a *api) callRaw(ctx context.Context, method, path string, w who, contentType string, payload []byte) callResult {
	return a.callRawKeyed(ctx, method, path, w, contentType, payload, "")
}

func (a *api) callRawKeyed(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string) callResult {
	return a.roundTrip(ctx, method, path, w, contentType, payload, key, nil)
}

// callForm sends one GET of an issue-list form through the forms' own client (api.forms), with
// the form's headers (routeForm.setHeaders), and reads its body to the last byte
// (routeForm.read): kept where the form keeps its bodies or the answer is no 2xx, discarded as it
// arrives otherwise. A body that ends early is cut, apart from an answer that never came.
func (a *api) callForm(ctx context.Context, path string, w who, form *routeForm) callResult {
	return a.roundTrip(ctx, http.MethodGet, path, w, "", nil, "", form)
}

// roundTrip sends one request and reads its answer, with what the client's trace saw of it; form
// is the issue-list form a request of callForm is one of, nil for every other request.
func (a *api) roundTrip(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string, form *routeForm) callResult {
	var getConn, gotConn, wrote atomic.Int64
	var connectErr atomic.Pointer[error]
	var conn atomic.Pointer[connInfo]
	trace := &httptrace.ClientTrace{
		GetConn: func(string) { getConn.Store(time.Now().UnixNano()) },
		GotConn: func(info httptrace.GotConnInfo) {
			gotConn.Store(time.Now().UnixNano())
			conn.Store(&connInfo{got: true, reused: info.Reused, wasIdle: info.WasIdle, idleTime: info.IdleTime})
		},
		ConnectDone: func(_, _ string, err error) {
			if err != nil {
				connectErr.Store(&err)
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(time.Now().UnixNano())
			}
		},
	}
	var rdr io.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, a.base+path, rdr)
	if err != nil {
		return callResult{err: err}
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	switch {
	case w.person != "":
		req.Header.Set("X-Dispatch-User", w.person)
	case w.token != "":
		req.Header.Set("Authorization", "Bearer "+w.token)
	default:
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	client := a.client
	if form != nil {
		client = a.forms
		form.setHeaders(req.Header)
	}
	res := callResult{start: time.Now().UnixNano()}
	resp, err := client.Do(req)
	if err == nil {
		res.status = resp.StatusCode
		res.etag = resp.Header.Get("ETag")
		res.replayed = resp.Header.Get(contracts.IdempotencyReplayedHeader) == "?1"
		res.attachment = isAttachment(resp.Header.Get("Content-Disposition"))
		if form != nil {
			res.body, res.bytes, err = form.read(resp)
			res.cut = err != nil
		} else {
			res.body, err = io.ReadAll(resp.Body)
		}
		_ = resp.Body.Close()
	}
	res.end = time.Now().UnixNano()
	res.err = err
	res.wrote = wrote.Load()
	if got := conn.Load(); got != nil {
		res.conn = *got
	}
	if g, h := getConn.Load(), gotConn.Load(); g != 0 && h >= g {
		res.connWait = time.Duration(h - g)
	}
	if res.status != 0 && res.status/100 != 2 {
		res.code = errorCode(res.body)
	}
	if err != nil {
		var dialErr error
		if p := connectErr.Load(); p != nil {
			dialErr = *p
		}
		res.connFailure = connFailureOf(err, dialErr, gotConn.Load() != 0)
	}
	return res
}

func isAttachment(disposition string) bool {
	kind, _, _ := strings.Cut(disposition, ";")
	return strings.EqualFold(strings.TrimSpace(kind), "attachment")
}

func (a *api) callRetry(ctx context.Context, method, path string, w who, body any) callResult {
	return a.callRetryKeyed(ctx, method, path, w, body, "")
}

func (a *api) callRetryKeyed(ctx context.Context, method, path string, w who, body any, key string) callResult {
	for attempt := 0; ; attempt++ {
		res := a.callKeyed(ctx, method, path, w, body, key)
		transient := res.transient() ||
			(key != "" && res.status == http.StatusConflict && errorCode(res.body) == contracts.IdempotencyKeyInFlight)
		if res.ok() || !transient || attempt >= 6 || ctx.Err() != nil {
			return res
		}
		time.Sleep(time.Second)
	}
}

func sessionActor(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }

const seedPerson = "person-seed"

func trunc(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}
