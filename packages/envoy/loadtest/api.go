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

// api is a Dispatch HTTP client: agent requests use the stack's shared bearer, or the credential
// their send names, and name a session actor in a write's body; a person's request names the
// person as the server takes one (setPerson): in the trusted identity header
// (DISPATCH_IDENTITY=header:X-Dispatch-User), or by the cookies of the person's sign-in.
type api struct {
	base   string
	token  string
	client *http.Client
}

const (
	apiDialTimeout    = 5 * time.Second
	apiRequestTimeout = 30 * time.Second
)

func newAPI(base, token string, maxIdle int) *api {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: apiDialTimeout}).DialContext,
		MaxIdleConns:        maxIdle,
		MaxIdleConnsPerHost: maxIdle,
		IdleConnTimeout:     90 * time.Second,
	}
	return &api{base: strings.TrimRight(base, "/"), token: token, client: &http.Client{Transport: tr, Timeout: apiRequestTimeout}}
}

// who is a request's identity: a person (setPerson) when person is set, the agent bearer
// otherwise.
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

// refusalCodes are the codes the generators count apart from other failed answers.
// If Dispatch does not return a code, its count stays at 0.
var refusalCodes = []string{"OVERLOADED", "DATABASE_BUSY", "REQUEST_TIMEOUT", "EDIT_QUEUE_FULL"}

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
	return a.callJSON(ctx, method, path, w, body, key, sendOptions{})
}

// callJSON marshals body (none when nil) and sends it under key and opts; the one JSON send that
// callKeyed and callMix share.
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

// callRaw sends one request whose body is payload under contentType (a multipart upload, say);
// a nil payload sends no body and no Content-Type.
func (a *api) callRaw(ctx context.Context, method, path string, w who, contentType string, payload []byte) callResult {
	return a.callRawKeyed(ctx, method, path, w, contentType, payload, "")
}

// callRawKeyed is callRaw under an idempotency key; an empty key sends none.
func (a *api) callRawKeyed(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string) callResult {
	return a.send(ctx, method, path, w, contentType, payload, key, sendOptions{})
}

// sendOptions are what a request of the mix replay sends beside the rest: the validator of its
// reader's last 2xx answer (If-None-Match, "" for none), no credential at all for a caller the
// request line names anonymous, and the agent credential it presents in the shared bearer's place
// (nil for the shared bearer).
type sendOptions struct {
	ifNoneMatch string
	anonymous   bool
	credential  *callerCredential
}

// callMix sends one request of the mix replay with a JSON body (none when body is nil) under opts.
func (a *api) callMix(ctx context.Context, method, path string, w who, body any, opts sendOptions) callResult {
	return a.callJSON(ctx, method, path, w, body, "", opts)
}

// send sends one request and reads the whole response.
func (a *api) send(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string, opts sendOptions) callResult {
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
	switch {
	case opts.anonymous:
	case w.person != "":
		if err := setPerson(ctx, req.Header, a.base, w.person, isWrite(method)); err != nil {
			return callResult{err: err}
		}
	case opts.credential != nil:
		if err := opts.credential.present(req.Header, method, a.base+path); err != nil {
			return callResult{err: err}
		}
	default:
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	if opts.ifNoneMatch != "" {
		req.Header.Set("If-None-Match", opts.ifNoneMatch)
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
	return retryCall(ctx, key, func() callResult { return a.callKeyed(ctx, method, path, w, body, key) })
}

// callRetryRawKeyed is callRetryKeyed of a body that is payload under contentType, as callRaw
// sends one.
func (a *api) callRetryRawKeyed(ctx context.Context, method, path string, w who, contentType string, payload []byte, key string) callResult {
	return retryCall(ctx, key, func() callResult { return a.callRawKeyed(ctx, method, path, w, contentType, payload, key) })
}

// retryCall makes call again, a second apart and up to six times, while it answers a transient
// failure or, for a write sent under key, 409 KEY_IN_FLIGHT.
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

// sessionActor is a write's actor body field for a session id, the form a request body and
// multipartFile's form both take.
func sessionActor(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }

// seedPerson is the person a seed creates its projects as, and so the person each seeded project
// names as its default assignee: who an issue of that project nobody holds, and a question on
// one, reaches. Every project names a person (internal/dispatch/store/migrations/
// 20261111210103_projects_default_assignee_not_null.up.sql), and the create takes the login the
// call names, else the person creating it, else the person its credential acts for
// (internal/dispatch/api/projects.go). A seed writes as a session under the stack's shared
// bearer, which acts for nobody, so its project create is the person's request instead
// (setPerson): that person is the second step, and the identity header or the person's sign-in
// records them as somebody who has signed in, which a login named in the call would have to be
// already, as a full member (access.OwnerAllowed, which the create holds its default to).
const seedPerson = "person-seed"

func trunc(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}
