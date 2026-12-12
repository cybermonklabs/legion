package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// api is a Dispatch HTTP client: agent requests use the stack's shared bearer and name a session
// actor in a write's body; a person's request names the person in the trusted identity header
// (DISPATCH_IDENTITY=header:X-Dispatch-User).
type api struct {
	base   string
	token  string
	client *http.Client
}

func newAPI(base, token string, maxIdle int) *api {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConns:        maxIdle,
		MaxIdleConnsPerHost: maxIdle,
		IdleConnTimeout:     90 * time.Second,
	}
	return &api{base: strings.TrimRight(base, "/"), token: token, client: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

// who is a request's identity: a person through the identity header when person is set, the
// agent bearer otherwise.
type who struct {
	person string
}

// callResult is one request's outcome. Times are wall-clock Unix nanoseconds, so they compare
// with receipt times and Postgres commit timestamps on the same box.
type callResult struct {
	status int
	body   []byte
	// code is the "code" of a failed response's JSON body (OVERLOADED, DATABASE_BUSY, ...), ""
	// for a 2xx answer or a body without one.
	code string
	// etag is the answer's ETag header, empty when it carries none.
	etag string
	// replayed is whether the answer carried contracts.IdempotencyReplayedHeader: Dispatch
	// answered it from the first request under its key rather than running it again.
	replayed bool
	// attachment is whether the answer's Content-Disposition gives the disposition type attachment
	// (isAttachment).
	attachment bool
	// start is when the client began the request; wrote is when the whole request was in the
	// socket (httptrace WroteRequest), 0 when it never got there; end is when the response body
	// was read.
	start, wrote, end int64
	// connWait is the client's own wait for a connection (httptrace GetConn to GotConn).
	connWait time.Duration
	// conn is the connection the request rode, as the trace reported it at GotConn.
	conn connInfo
	err  error
	// connFailure classifies err (connFailureOf), "" when err is nil.
	connFailure string
}

// connInfo is what the client's trace said about the connection a request rode (httptrace
// GotConnInfo): whether the transport took it from its idle pool instead of dialing a new one,
// whether it had been idle, and for how long. A request answered with a bare EOF rode a
// connection the server had already closed, or closed in the same instant, and these three say
// whether that connection came out of the pool and how long it had sat there (INFRA-592); the
// round-22 run recorded none of it, so its four EOFs could not be told apart from a dial that
// lost a race.
type connInfo struct {
	// got is set once the trace reported a connection; the rest mean nothing without it.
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

// errorCode is the code a non-2xx answer's body names; "" for a 2xx answer or a transport error.
func (r callResult) errorCode() string {
	if r.err != nil || r.status/100 == 2 {
		return ""
	}
	return errorCode(r.body)
}

// landed says the keyed write this answers ran and Dispatch gives no copy of its answer: a 409
// KEY_COMMITTED (it landed before its answer was lost) or a replayed 2xx whose body reads
// ANSWER_NOT_KEPT (contracts.IdempotencyKeyCommitted, IdempotencyAnswerNotKept). What it made is
// there, and is read back for anything its caller needs of it; it is no refusal.
func (r callResult) landed() bool {
	if r.err != nil {
		return false
	}
	if r.status == http.StatusConflict {
		return errorCode(r.body) == contracts.IdempotencyKeyCommitted
	}
	return r.replayed && r.status/100 == 2 && errorCode(r.body) == contracts.IdempotencyAnswerNotKept
}

// createStands says the object a keyed create makes is there: the create succeeded (ok), it
// landed under its key (landed), or Dispatch answered existsCode, the code the create's route
// refuses an object already there with (PROJECT_EXISTS for a project); "" names no such code. A
// bare 409 is not enough: under a key it can also be KEY_IN_FLIGHT, a write that has not
// finished, which callRetryKeyed still answers once its tries run out.
func (r callResult) createStands(existsCode string) bool {
	return r.ok() || r.landed() || (existsCode != "" && r.errorCode() == existsCode)
}

// transient is a failure worth retrying: a transport error or an outage status
// (httpoutage.Is: a 408, a 429 or a 5xx).
func (r callResult) transient() bool {
	return r.err != nil || httpoutage.Is(r.status)
}

// arrival is when the request reached Dispatch's socket, or its start when the trace never saw
// the write complete.
func (r callResult) arrival() int64 {
	if r.wrote != 0 {
		return r.wrote
	}
	return r.start
}

// refusalCodes are the codes the generators count apart from other failed answers, in the order
// the tables show them. If Dispatch does not return a code, its count stays at 0.
var refusalCodes = []string{
	"OVERLOADED", "DATABASE_BUSY", "REQUEST_TIMEOUT", "EDIT_QUEUE_FULL",
	"SERVICE_BUSY", "BODY_STALLED", "BODY_TOO_SLOW", "DOC_SERVICE_UNAVAILABLE",
}

// The classes of a request that got no complete response (connFailureOf), in the order the
// tables show them.
const (
	connectTimeout  = "connect_timeout"
	connectRefused  = "connect_refused"
	connReset       = "reset"
	responseTimeout = "response_timeout"
)

var connFailureClasses = []string{connectTimeout, connectRefused, connReset, responseTimeout}

// connFailureOf classifies a request's transport error by whether the request trace saw it get a
// connection (GotConn). Without one: connect_refused when the dial was refused, connect_timeout
// when the dial timed out (ConnectDone's error, connectErr) or the client timed out waiting for a
// connection, reset otherwise. With one: response_timeout when the client timed out waiting for
// or reading the response, reset otherwise (a reset or EOF on the connection).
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

// errorCode is the code a Dispatch error body names (writeError writes {"error": ..., "code": ...});
// "" when the body names none or is not JSON at all.
func errorCode(body []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Code
}

// refusalSummary splits a generator's failed operations: the answers that carry one of
// refusalCodes, the other failed answers, the connection-level failures by class, and how long a
// 429 or 503 answer took.
type refusalSummary struct {
	// Codes counts the answers outside 2xx by refusal code; every code of refusalCodes is a key.
	Codes map[string]int `json:"codes"`
	// OtherNon2xx counts the answers outside 2xx with any other code, or none.
	OtherNon2xx int `json:"other_non_2xx"`
	// ConnectionFailures counts the operations that got no complete response, by class
	// (connFailureOf); every class of connFailureClasses is a key.
	ConnectionFailures map[string]int `json:"connection_failures"`
	// RefusalMs is the latency of the 429 and 503 answers, from arrival to the end of the body.
	RefusalMs stat `json:"refusal_ms"`
}

// refusalTally builds a refusalSummary one operation at a time.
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

// add counts one operation: transport is set when it got no complete response (connFailure its
// class, "" when it has none, such as an upload whose spec read answered without a token);
// otherwise status and code are its answer's, and latencyMs its latency.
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

// call sends one request with a JSON body (none when body is nil) and reads the whole response.
func (a *api) call(ctx context.Context, method, path string, w who, body any) callResult {
	return a.callKeyed(ctx, method, path, w, body, "")
}

// callKeyed is call under an idempotency key (contracts.IdempotencyKeyHeader): Dispatch runs the
// write of a key once and replays its stored answer to every later request under that key, so a
// retry of a write whose answer was lost adds no second version. An empty key sends none, which
// is what every unkeyed caller does.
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

// callRaw sends one request whose body is payload under contentType (a multipart upload, say);
// a nil payload sends no body and no Content-Type.
func (a *api) callRaw(ctx context.Context, method, path string, w who, contentType string, payload []byte) callResult {
	return a.callRawKeyed(ctx, method, path, w, contentType, payload, "")
}

// callRawKeyed is callRaw under an idempotency key; an empty key sends none.
func (a *api) callRawKeyed(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string) callResult {
	var getConn, gotConn, wrote atomic.Int64
	var connectErr atomic.Pointer[error]
	var conn atomic.Pointer[connInfo]
	trace := &httptrace.ClientTrace{
		GetConn: func(string) { getConn.Store(time.Now().UnixNano()) },
		GotConn: func(info httptrace.GotConnInfo) {
			gotConn.Store(time.Now().UnixNano())
			// The latest, so a request the transport retried on a second connection names
			// the one it was answered on.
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
	if w.person != "" {
		req.Header.Set("X-Dispatch-User", w.person)
	} else {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	res := callResult{start: time.Now().UnixNano()}
	resp, err := a.client.Do(req)
	if err == nil {
		res.status = resp.StatusCode
		res.etag = resp.Header.Get("ETag")
		res.replayed = resp.Header.Get(contracts.IdempotencyReplayedHeader) == "?1"
		res.attachment = isAttachment(resp.Header.Get("Content-Disposition"))
		res.body, err = io.ReadAll(resp.Body)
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

// isAttachment is whether a Content-Disposition value gives the disposition type attachment (RFC
// 6266 section 4.2), in any letter case and with or without parameters. Dispatch sends it with a
// version that stores a file's bytes (a document keeps those of the file it was before a Markdown
// upload made it one) and with a download (attachmentDisposition,
// internal/dispatch/api/artifact_files.go), and never with a document version's JSON, whose
// fields a file's bytes can spell.
func isAttachment(disposition string) bool {
	kind, _, _ := strings.Cut(disposition, ";")
	return strings.EqualFold(strings.TrimSpace(kind), "attachment")
}

// callRetry retries a transient failure (a transport error, a 408, a 429 or a 5xx) once a second,
// up to six times, as the seed always has; any other answer returns at once.
func (a *api) callRetry(ctx context.Context, method, path string, w who, body any) callResult {
	return a.callRetryKeyed(ctx, method, path, w, body, "")
}

// callRetryKeyed is callRetry under an idempotency key. A repeat that reaches Dispatch while the
// key's first request still runs is 409 KEY_IN_FLIGHT, which this retries too: under a key that
// answer says the write is running once, not that it must be sent again.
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

// findListed GETs path, a route that answers a JSON array of objects, and returns the strings
// that fields name in the sole element whose field match is the string want when each of fields
// decodes as a string, nil, nil when no element matches (or that sole element lacks a string
// field), and an error when more than one element matches want, so an ambiguous list never names
// an object of another run. A keyed write that landed with no answer to give (callResult.landed)
// made its object all the same, and its route's own list holds it under a field the write set.
func (a *api) findListed(ctx context.Context, path, match, want string, fields ...string) ([]string, error) {
	res := a.callRetry(ctx, "GET", path, who{}, nil)
	if !res.ok() {
		return nil, fmt.Errorf("GET %s: %d %s", path, res.status, loopAnswerCode(res))
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	var matched map[string]json.RawMessage
	matches := 0
	for _, row := range rows {
		var got string
		if json.Unmarshal(row[match], &got) != nil || got != want {
			continue
		}
		matches++
		if matches > 1 {
			return nil, fmt.Errorf("GET %s lists more than one element whose %s is %q", path, match, want)
		}
		matched = row
	}
	if matches == 0 {
		return nil, nil
	}
	found := make([]string, len(fields))
	for i, field := range fields {
		if json.Unmarshal(matched[field], &found[i]) != nil {
			return nil, nil
		}
	}
	return found, nil
}

// sessionActor is a write's actor body field for a session id, the form a request body and
// multipartFile's form both take.
func sessionActor(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }

// seedPerson is the person a seed creates its projects as, and so the person each seeded project
// names as its default assignee: who an issue of that project nobody holds, and a question on
// one, reaches. Every project names a person (internal/dispatch/store/migrations/
// 20261111210103_projects_default_assignee_not_null.up.sql), and the create takes the login the
// call names, else the person creating it, else the person its credential acts for
// (internal/dispatch/api/projects.go). A seed writes as a session under the stack's shared
// bearer, which acts for nobody, so its project create carries the identity header instead: that
// person is the second step, and the header records them as somebody who has signed in
// (internal/dispatch/identity.HeaderIdentity.Login), which a login named in the call would have
// to be already (allowedLogin).
const seedPerson = "person-seed"

func trunc(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}
