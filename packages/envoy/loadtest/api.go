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
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/nettimeout"
)

type api struct {
	base        string
	token       string
	client      *http.Client
	forms       *http.Client
	conditional conditionalReads
	journal     *writeJournal
}

const (
	apiDialTimeout    = 5 * time.Second
	apiRequestTimeout = 30 * time.Second
)

func newAPI(base, token string, maxIdle int) *api {
	forms := keepingTransport(maxIdle)
	forms.DisableCompression = true
	return &api{base: strings.TrimRight(base, "/"), token: token, client: &http.Client{Transport: keepingTransport(maxIdle), Timeout: apiRequestTimeout},
		forms: &http.Client{Transport: forms, Timeout: issueListTimeout}}
}

// driverIdleConns is more connections than one address has local ports for, so the driver closes none
// that a slow moment of the server made it open. A closed one holds its port for a minute, and a
// driver that closed those over a limit ran out of ports and could not send again.
const driverIdleConns = 1 << 16

func keepingTransport(maxIdle int) *http.Transport {
	return &http.Transport{
		DialContext:         (&net.Dialer{Timeout: apiDialTimeout}).DialContext,
		MaxIdleConns:        maxIdle,
		MaxIdleConnsPerHost: maxIdle,
		IdleConnTimeout:     90 * time.Second,
	}
}

func noRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: refuseRedirect}
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func redactToken(err error, token string) error {
	if err != nil && token != "" {
		if message := err.Error(); strings.Contains(message, token) {
			return errors.New(strings.ReplaceAll(message, token, "[redacted]"))
		}
	}
	return err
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
	process           string
	received          int64
	transportAttempts int64
	connWait          time.Duration
	conn              connInfo
	err               error
	connFailure       string
	cut               bool
	bytes             int64
	decoded           int64
	whole             *wholeRead
}

type connInfo struct {
	got      bool
	reused   bool
	wasIdle  bool
	idleTime time.Duration
}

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

func (r callResult) mayHaveLanded() bool {
	return r.err != nil || r.status/100 == 5 || r.code == contracts.IdempotencyKeyInFlight || r.code == contracts.IdempotencyKeyCommitted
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

var refusalCodes = []string{"OVERLOADED", "DATABASE_BUSY", "REQUEST_TIMEOUT", "EDIT_QUEUE_FULL", "BROKER_TOKEN_RATE_LIMITED"}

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
	return a.callJSON(ctx, method, path, w, body, key, sendOptions{})
}

func (a *api) callJSON(ctx context.Context, method, path string, w who, body any, key string, opts sendOptions) callResult {
	if body == nil {
		return a.send(ctx, method, path, w, "", nil, key, opts)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return callResult{err: err}
	}
	return a.send(ctx, method, path, w, "application/json", payload, key, opts)
}

func (a *api) callRaw(ctx context.Context, method, path string, w who, contentType string, payload []byte) callResult {
	return a.callRawKeyed(ctx, method, path, w, contentType, payload, "")
}

func (a *api) callRawKeyed(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string) callResult {
	return a.send(ctx, method, path, w, contentType, payload, key, sendOptions{})
}

type sendOptions struct {
	ifNoneMatch string
	userAgent   string
	anonymous   bool
	credential  *callerCredential
	trees       bool
	plain       bool
	asks        bool
	form        *encodedForm
	unread      bool
}

func (a *api) callMix(ctx context.Context, method, path string, w who, body any, opts sendOptions) callResult {
	return a.callJSON(ctx, method, path, w, body, "", opts)
}

func (a *api) send(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string, opts sendOptions) callResult {
	res := callResult{start: time.Now().UnixNano()}
	var getConn, gotConn, wrote atomic.Int64
	var transportAttempts atomic.Int64
	var connectErr atomic.Pointer[error]
	var conn atomic.Pointer[connInfo]
	trace := &httptrace.ClientTrace{
		GetConn: func(string) { getConn.Store(time.Now().UnixNano()) },
		GotConn: func(info httptrace.GotConnInfo) {
			transportAttempts.Add(1)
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
		res.end, res.err = time.Now().UnixNano(), err
		return res
	}
	req.Header.Set("Accept", "application/json")
	if opts.ifNoneMatch != "" {
		req.Header.Set("If-None-Match", opts.ifNoneMatch)
	}
	if opts.userAgent != "" {
		req.Header.Set("User-Agent", opts.userAgent)
	}
	routeCostTagReferences(req)
	if payload != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	switch {
	case opts.anonymous:
	case w.person != "":
		if err := setPerson(ctx, req.Header, a.base, w.person, isWrite(method)); err != nil {
			res.end, res.err = time.Now().UnixNano(), err
			return res
		}
	case opts.credential != nil:
		if err := opts.credential.present(req.Header, method, a.base+path); err != nil {
			res.end, res.err = time.Now().UnixNano(), err
			return res
		}
	case w.token != "":
		req.Header.Set("Authorization", "Bearer "+w.token)
	default:
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	if opts.trees {
		req.Header.Set(dispatchTreesHeader, "1")
	}
	if opts.asks {
		req.Header.Set(contracts.DispatchAsksHeader, "1")
	}
	client := a.client
	if opts.form != nil {
		client = a.forms
		opts.form.setHeaders(req.Header)
	} else if opts.plain {
		req.Header.Set("Accept-Encoding", encodingIdentity)
	} else {
		req.Header.Set("Accept-Encoding", encodingGzip)
	}
	res.start = time.Now().UnixNano()
	resp, err := client.Do(req)

	if err == nil {
		res.status = resp.StatusCode
		if processes := resp.Header.Values("X-Dispatch-Process"); len(processes) == 1 &&
			processes[0] != "" && !strings.ContainsFunc(processes[0], func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			res.process = processes[0]
		}
		res.received = time.Now().UnixNano()
		res.etag = resp.Header.Get("ETag")
		res.replayed = resp.Header.Get(contracts.IdempotencyReplayedHeader) == "?1"
		res.attachment = isAttachment(resp.Header.Get("Content-Disposition"))
		switch form := opts.form; {
		case form != nil && form.whole && resp.StatusCode/100 == 2:
			res.whole, res.bytes, err = form.readWhole(resp)
			res.cut = err != nil
		case form != nil:
			res.body, res.bytes, err = form.read(resp)
			res.cut = err != nil
		case opts.unread && resp.StatusCode/100 == 2:
			res.decoded, res.bytes, err = countAnswer(resp)
		default:
			res.body, res.bytes, err = readSentAnswer(resp)
			res.decoded = int64(len(res.body))
		}
		_ = resp.Body.Close()
	}
	res.end = time.Now().UnixNano()
	res.err = err
	res.wrote = wrote.Load()
	res.transportAttempts = transportAttempts.Load()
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
	if a.journal != nil && isWrite(method) {
		a.journal.record(method, path, w.person, key, payload, res)
	}
	return res
}

// transportErrorText is err without the URL that net/http puts before it: the URL can hold an owner, a
// repository, a branch or a file of the copy.
func transportErrorText(err error) string {
	var failed *url.Error
	if errors.As(err, &failed) {
		return failed.Err.Error()
	}
	return err.Error()
}

func isAttachment(disposition string) bool {
	kind, _, _ := strings.Cut(disposition, ";")
	return strings.EqualFold(strings.TrimSpace(kind), "attachment")
}

func (a *api) callRetry(ctx context.Context, method, path string, w who, body any) callResult {
	return a.callRetryKeyed(ctx, method, path, w, body, "")
}

func (a *api) callRetryKeyed(ctx context.Context, method, path string, w who, body any, key string) callResult {
	return retryCall(ctx, key, func() callResult { return a.callKeyed(ctx, method, path, w, body, key) })
}

func (a *api) callRetryRawKeyed(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string) callResult {
	return retryCall(ctx, key, func() callResult { return a.callRawKeyed(ctx, method, path, w, contentType, payload, key) })
}

func retryCall(ctx context.Context, key string, call func() callResult) callResult {
	for attempt := 0; ; attempt++ {
		res := call()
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
