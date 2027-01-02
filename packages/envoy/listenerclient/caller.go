package listenerclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/writeoutcome"
	"github.com/sjawhar/envoy/listenerwire"
)

// The values of Error.Applied.
const (
	AppliedYes        = "yes"
	AppliedNo         = "no"
	AppliedUnknown    = "unknown"
	AppliedAnswerLost = "answer_lost"
	AppliedConflict   = "conflict"
)

// Options names the listener and the credential its calls carry. BaseURL is the listener's URL,
// envoysettings.Settings.Listener: its user information goes as Basic authorization only when the
// call sends no bearer and makes no broker trade, and no error repeats its password. Proxy is
// envoysettings.Settings.Proxy, the proxy the calls go through; nil goes direct, and the process
// environment is never read. UserAgent goes on every request, the broker trade's included. Bearer,
// when set, is the credential, and no broker trade is made. Lookup reads the caller's environment
// for the broker route; nil reads nothing. OwnerSession is the session the broker trade names (the
// socket's session, or the detected session); when it is empty the broker client chooses the
// trade's name from Lookup. Managed says the caller runs under a socket or the Go harness: with no
// bearer it sends nothing unless a trade for OwnerSession succeeds. Transport carries the requests;
// nil is a copy of http.DefaultTransport that uses Proxy. An *http.Transport is copied once, so that
// the copy's connections count the bytes the request wrote; through another RoundTripper, an open
// connection counts as a byte of the request sent.
type Options struct {
	BaseURL      string
	Proxy        *url.URL
	UserAgent    string
	Bearer       string
	Lookup       func(string) string
	OwnerSession string
	Managed      bool
	Transport    http.RoundTripper
}

// String describes the options without credential data.
func (Options) String() string { return "listenerclient.Options" }

// GoString describes the options without credential data.
func (Options) GoString() string { return "listenerclient.Options" }

// Error is a call that did not end done: a refusal, a kept message, a taken key, or an outcome that
// could not be confirmed. Code is the listener's code, or one of this package's (KEPT, KEY_TAKEN,
// TRANSPORT, INVALID_ANSWER, NOT_SIGNED_IN, FORBIDDEN, SERVER_LACKS_OPERATION, SERVER_REFUSED,
// RATE_LIMITED, CREDENTIAL_SESSION_MISMATCH, INVALID_IDEMPOTENCY_KEY, INVALID_INVOCATION_ID,
// INVALID_LISTENER_URL, INVALID_REQUEST, INVALID_SESSION_TOTAL, CANCELLED). RequestID is the
// answer's X-Request-Id header, which the listener itself does not set; a proxy in front of it may.
// Kept is the 202 answer of a send. CANCELLED is a call whose context ended before the listener's
// whole answer was read: it is not tried again, Unwrap gives the context's error (context.Canceled or
// context.DeadlineExceeded), and Applied is the outcome that the request's bytes and the answer's
// status give, as writeoutcome.Judge says: no when nothing of a write went out or a refusal came,
// unknown when a write went out and no status, a 408 or a 5xx came, answer_lost for a 2xx.
type Error struct {
	Code           string
	Detail         string
	Expected       []string
	Status         int
	RequestID      string
	Applied        string
	Retryable      bool
	IdempotencyKey string
	Kept           *listenerwire.KeptSendResponse
	cause          error
}

func (e *Error) Error() string { return fmt.Sprintf("envoy listener: %s: %s", e.Code, e.Detail) }

// Unwrap gives the context's error of a CANCELLED call, and nil for any other code.
func (e *Error) Unwrap() error { return e.cause }

// Result is one answer: the decoded value, the body as it came, the status and the headers.
type Result[T any] struct {
	Value   T
	Raw     []byte
	Status  int
	Headers http.Header
}

// Caller is the Go client of the Envoy listener's HTTP API for the envoy command, envoy mcp serve
// and other Go callers that hold a credential. It calls one listener with one credential and is
// safe for concurrent use. Every request and answer is the listener's own type from
// listenerwire, and every call gives the caller the answer's bytes as they came beside the decoded
// value. It reads no process environment (the caller passes a lookup function), prints nothing,
// and never puts a bearer, a traded token or a DPoP proof in an error or a String.
//
// A call ends in one of these outcomes, which writeoutcome.Judge gives from the request's bytes on
// the connection, the answer's status, whether its body came whole, and its stable code. Done: a 2xx
// answer other than 202. Kept: a 202 answer to a write, whatever its body, a failure for the caller
// (code KEPT, Applied "yes"). A definite refusal: a 4xx answer the listener gives as final, with its
// code, expected fields and request id, a 408 or 5xx whose stable code says that nothing was stored,
// or a local check that refuses before any request (Applied "no"). Key taken: a 409 whose code is
// key_taken, or the listener's answer to a keyed write whose idempotency key another sender's
// message holds, that message scrubbed of its sender and body (the client advertises Envoy-Reads:
// key-taken for it); that is Applied "conflict". The same caller reusing its own key gets its
// earlier message back with duplicate set, which is done. Unknown: a write whose request may have
// reached the listener and whose answer was lost, or was a 5xx or 408 with no such code after the
// last attempt (Applied "unknown", with the key to send again); a second attempt that is refused, is
// not made or sends nothing leaves a first unknown attempt unknown. No receipt: a 2xx answer other
// than 202 to a send or publish whose body was cut, or that is no listener receipt because it names
// no event_id or cannot be read, is code INVALID_ANSWER, Applied "answer_lost", with the key.
//
// Each request is a Client's: Client's code builds it with the bearer, sends it and reads its
// answer. The Caller adds its User-Agent and, on a keyed write, the Envoy-Reads header; its own Doer
// adds a traded credential. A write permit that refuses an attempt before any byte of it went out
// (a writeoutcome.Refusal from the transport) ends the call with that refusal's code and status.
//
// The retry schedule is the TypeScript transport's (packages/envoy-client/src/transport.ts, with
// LISTENER_CALL_ATTEMPTS, LISTENER_CALL_TIMEOUT_MS and LISTENER_CALL_RETRY_DELAY_MS of
// packages/contracts/src/envoy-session.ts): at most two attempts of at most 5 s each, and a pause
// drawn at random from 125 to 250 ms between them. A call that failed before the first byte of its
// request went out on a connection to the listener takes the second attempt, a write with no key
// too; an open connection on which no byte went out and a broker trade the call makes first are
// no such byte. A trade that fails inside a call is NOT_SIGNED_IN, Applied "no", and takes the
// second attempt too. Once a byte of the request went out, a read takes the second attempt after
// no answer, a 5xx or a 408, and so does a keyed write, with the same key; a write with no key is
// never sent again, since a second copy could act twice. The listener's subscribe route merges the
// topics it names into the session's topics, so a subscribe that names one topic adds it and keeps
// the rest.
type Caller struct {
	listener       Client
	agent, session string
	traded         bool
	credentials    *credentialRecord
}

// String describes the client without credential data.
func (*Caller) String() string { return "listenerclient.Caller" }

// GoString describes the client without credential data.
func (*Caller) GoString() string { return "listenerclient.Caller" }

const attemptBound = 5 * time.Second

// Transport is a copy of http.DefaultTransport that goes through proxy (nil goes direct) and
// never reads a proxy from the process environment.
func Transport(proxy *url.URL) *http.Transport {
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = http.ProxyURL(proxy)
	return direct
}

// NewCaller checks the listener URL and settles the credential: the bearer, or a broker trade made now
// (a failed trade is an error, and nothing is sent), or none for a standalone caller with no
// broker route.
func NewCaller(ctx context.Context, o Options) (*Caller, error) {
	base, err := url.Parse(strings.TrimRight(o.BaseURL, "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, localError("INVALID_LISTENER_URL", "the listener address must be an http or https URL without a query or a fragment")
	}
	user := base.User
	base.User = nil
	if o.Transport == nil {
		o.Transport = Transport(o.Proxy)
	}
	c := &Caller{agent: o.UserAgent, credentials: &credentialRecord{}}
	if password, ok := user.Password(); ok && password != "" {
		c.credentials.add(password)
	}
	transport, session, traded, err := credentialTransport(ctx, o, c.credentials)
	if err != nil {
		return nil, err
	}
	if user != nil && o.Bearer == "" && !traded {
		transport = basicAuthorization{next: transport, user: user}
	}
	c.session, c.traded = session, traded
	c.listener = Client{
		URL:   strings.TrimRight(base.String(), "/"),
		Token: o.Bearer,
		HTTP:  &http.Client{Transport: transport, Timeout: attemptBound, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	return c, nil
}

type basicAuthorization struct {
	next http.RoundTripper
	user *url.Userinfo
}

func (b basicAuthorization) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") != "" {
		return b.next.RoundTrip(r)
	}
	password, _ := b.user.Password()
	r = r.Clone(r.Context())
	r.SetBasicAuth(b.user.Username(), password)
	return b.next.RoundTrip(r)
}

// CredentialSession is the session the broker trade named, or empty for a bearer or no
// credential.
func (c *Caller) CredentialSession() string { return c.session }

// BroadcastKey is session broadcast's idempotency key for one recipient: the version-5 UUID of the
// recipient's session id in the namespace of the invocation id.
func BroadcastKey(invocationID, session string) (string, error) {
	ns, err := uuid.Parse(invocationID)
	if err != nil {
		return "", localError("INVALID_INVOCATION_ID", "the invocation id must be a UUID")
	}
	return uuid.NewSHA1(ns, []byte(session)).String(), nil
}

func localError(code, detail string) *Error {
	return &Error{Code: code, Detail: detail, Applied: AppliedNo}
}

var keyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

func (c *Caller) prepare(message *listenerwire.MessageBody) error {
	message.Source = "agent"
	if message.IdempotencyKey == "" {
		message.IdempotencyKey = uuid.NewString()
	}
	if !keyPattern.MatchString(message.IdempotencyKey) {
		return localError("INVALID_IDEMPOTENCY_KEY", "the idempotency key must match "+contracts.IdempotencyKeyPattern)
	}
	return c.checkOwner(message.SourceSession)
}

func (c *Caller) checkOwner(source string) error {
	source = strings.TrimSpace(source)
	if !c.traded || source == "" {
		return nil
	}
	owner, alias := contracts.TaskSubagentOwner(source)
	if !alias {
		owner = source
	}
	if c.session != owner {
		return localError("CREDENTIAL_SESSION_MISMATCH", "the credential is for session "+c.session+", which does not own the source session "+source)
	}
	return nil
}

const (
	sendRoute    = "/v1/messages/send"
	publishRoute = "/v1/messages/publish"
)

// Send sends one direct message (POST /v1/messages/send) with source "agent" and an idempotency
// key (a random one when the request has none).
func (c *Caller) Send(ctx context.Context, body listenerwire.SendRequest) (Result[listenerwire.SendResponse], error) {
	if err := c.prepare(&body.MessageBody); err != nil {
		return Result[listenerwire.SendResponse]{}, err
	}
	return call[listenerwire.SendResponse](ctx, c, http.MethodPost, sendRoute, body, body.IdempotencyKey)
}

// Publish publishes one message to a topic (POST /v1/messages/publish), as Send does. A nil Keep
// sends no keep key.
func (c *Caller) Publish(ctx context.Context, body listenerwire.PublishRequest) (Result[listenerwire.PublishResponse], error) {
	if err := c.prepare(&body.MessageBody); err != nil {
		return Result[listenerwire.PublishResponse]{}, err
	}
	return call[listenerwire.PublishResponse](ctx, c, http.MethodPost, publishRoute, body, body.IdempotencyKey)
}

// Subscribe adds the named topics to the session's topics (POST /v1/interests/subscribe).
func (c *Caller) Subscribe(ctx context.Context, body listenerwire.SubscribeRequest) (Result[listenerwire.SubscribeResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.SubscribeResponse]{}, err
	}
	return call[listenerwire.SubscribeResponse](ctx, c, http.MethodPost, "/v1/interests/subscribe", body, "")
}

// Unsubscribe removes the named topics, or every topic when it names none (POST
// /v1/interests/unsubscribe).
func (c *Caller) Unsubscribe(ctx context.Context, body listenerwire.UnsubscribeRequest) (Result[listenerwire.UnsubscribeResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.UnsubscribeResponse]{}, err
	}
	return call[listenerwire.UnsubscribeResponse](ctx, c, http.MethodPost, "/v1/interests/unsubscribe", body, "")
}

// Interest reads a session's interest record (GET /v1/interests/<session>).
func (c *Caller) Interest(ctx context.Context, session string) (Result[listenerwire.InterestRow], error) {
	return call[listenerwire.InterestRow](ctx, c, http.MethodGet, "/v1/interests/"+url.PathEscape(session), nil, "")
}

// SetRole claims a role for a session (POST /v1/roles/set).
func (c *Caller) SetRole(ctx context.Context, body listenerwire.RoleSetRequest) (Result[listenerwire.RoleSetResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.RoleSetResponse]{}, err
	}
	return call[listenerwire.RoleSetResponse](ctx, c, http.MethodPost, "/v1/roles/set", body, "")
}

func call[T any](ctx context.Context, c *Caller, method, path string, input any, key string) (Result[T], error) {
	var body []byte
	if input != nil {
		var err error
		if body, err = json.Marshal(input); err != nil {
			return Result[T]{}, localError("INVALID_REQUEST", "the listener request could not be encoded")
		}
	}
	readable := func(raw []byte) string {
		var value T
		if json.Unmarshal(raw, &value) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return "the listener's answer could not be read"
		}
		if path == sendRoute || path == publishRoute {
			return receiptProblem(raw)
		}
		return ""
	}
	raw, fault := c.requestReading(ctx, method, path, body, key, readable)
	result := Result[T]{Raw: raw.Raw, Status: raw.Status, Headers: raw.Headers}
	if fault == nil || fault.Code == "KEPT" {
		_ = json.Unmarshal(raw.Raw, &result.Value)
	}
	if fault != nil {
		return result, fault
	}
	return result, nil
}

func (c *Caller) request(ctx context.Context, method, path string, body []byte, key string) (Result[struct{}], *Error) {
	return c.requestReading(ctx, method, path, body, key, func([]byte) string { return "" })
}

func (c *Caller) requestReading(ctx context.Context, method, path string, body []byte, key string, readable func([]byte) string) (Result[struct{}], *Error) {
	const attempts = 2
	var earlier writeoutcome.Verdict
	var earlierFault *Error
	var earlierResult Result[struct{}]
	for n := 1; ; n++ {
		var result Result[struct{}]
		var fault *Error
		var verdict writeoutcome.Verdict
		if n > 1 && !pause(ctx) {
			verdict = writeoutcome.Judge(writeoutcome.Attempt{Write: method != http.MethodGet, Keyed: key != "", Cancelled: true})
			fault = c.problem(ctx, key, writeoutcome.Attempt{Cancelled: true}, verdict, result, "")
		} else {
			result, fault, verdict = c.attempt(ctx, method, path, body, key, readable)
		}
		if n > 1 && writeoutcome.After(earlier, verdict) != verdict {
			return earlierResult, unsettled(earlierFault, fault)
		}
		if !verdict.Again || n >= attempts {
			return result, fault
		}
		earlier, earlierFault, earlierResult = verdict, fault, result
	}
}

func unsettled(earlier, last *Error) *Error {
	e := *earlier
	evidence := last.Code + ": " + last.Detail
	if last.Status != 0 {
		evidence = fmt.Sprintf("with status %d, %s", last.Status, evidence)
	}
	e.Detail = earlier.Detail + "; the second attempt ended " + evidence + ", which does not settle the first"
	return &e
}

func pause(ctx context.Context) bool {
	timer := time.NewTimer(time.Duration(125+rand.IntN(126)) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type traceKey struct{}

type listenerTrace struct {
	reached   atomic.Bool
	counting  atomic.Bool
	mu        sync.Mutex
	conns     []tracedConn
	uncounted bool
}

type tracedConn struct {
	conn   *countedConn
	mark   int64
	marked bool
}

func (t *listenerTrace) got(conn net.Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	counted, multiplexed := countedOf(conn)
	if counted == nil {
		t.uncounted = true
		return
	}
	traced := tracedConn{conn: counted}
	if !multiplexed {
		traced.mark, traced.marked = counted.written.Load(), true
	}
	t.conns = append(t.conns, traced)
}

func (t *listenerTrace) wroteHeaderField() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.conns); n > 0 && !t.conns[n-1].marked {
		t.conns[n-1].mark, t.conns[n-1].marked = t.conns[n-1].conn.written.Load(), true
	}
}

func (t *listenerTrace) bytes() writeoutcome.Bytes {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.counting.Load() || t.uncounted {
		return writeoutcome.BytesUnknown
	}
	for _, traced := range t.conns {
		if traced.marked && traced.conn.written.Load() > traced.mark {
			return writeoutcome.BytesSome
		}
	}
	return writeoutcome.BytesNone
}

func countedOf(conn net.Conn) (counted *countedConn, multiplexed bool) {
	for {
		switch c := conn.(type) {
		case *countedConn:
			return c, multiplexed
		case *tls.Conn:
			multiplexed = c.ConnectionState().NegotiatedProtocol == "h2"
			conn = c.NetConn()
		default:
			return nil, false
		}
	}
}

type countedConn struct {
	net.Conn
	written atomic.Int64
}

func (c *countedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.written.Add(int64(n))
	return n, err
}

var countingTransports sync.Map

func countingTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	original, ok := base.(*http.Transport)
	if !ok {
		return base
	}
	if counting, ok := countingTransports.Load(original); ok {
		return counting.(*http.Transport)
	}
	counting := original.Clone()
	dial := counting.DialContext
	if dial == nil && counting.Dial != nil {
		legacy := counting.Dial
		dial = func(_ context.Context, network, address string) (net.Conn, error) { return legacy(network, address) }
	}
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	counting.Dial = nil
	counting.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &countedConn{Conn: conn}, nil
	}
	stored, _ := countingTransports.LoadOrStore(original, counting)
	return stored.(*http.Transport)
}

type listenerConnection struct{ base http.RoundTripper }

func (t listenerConnection) RoundTrip(r *http.Request) (*http.Response, error) {
	if trace, ok := r.Context().Value(traceKey{}).(*listenerTrace); ok {
		trace.reached.Store(true)
		_, counting := t.base.(*http.Transport)
		trace.counting.Store(counting)
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
			GotConn:          func(info httptrace.GotConnInfo) { trace.got(info.Conn) },
			WroteHeaderField: func(string, []string) { trace.wroteHeaderField() },
		}))
	}
	return t.base.RoundTrip(r)
}

func (c *Caller) attempt(ctx context.Context, method, path string, body []byte, key string, readable func([]byte) string) (Result[struct{}], *Error, writeoutcome.Verdict) {
	trace := new(listenerTrace)
	request, err := c.listener.newRequest(context.WithValue(ctx, traceKey{}, trace), method, path, body)
	if err != nil {
		return Result[struct{}]{}, localError("INVALID_REQUEST", "the listener request could not be built"), writeoutcome.Verdict{Outcome: writeoutcome.Failed}
	}
	request.GetBody = nil
	if c.agent != "" {
		request.Header.Set("User-Agent", c.agent)
	}
	if key != "" {
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	}
	got, err := c.listener.exchange(request)
	a := writeoutcome.Attempt{Write: method != http.MethodGet, Keyed: key != "", Cancelled: ctx.Err() != nil}
	if err != nil {
		var refusal *writeoutcome.Refusal
		switch {
		case errors.As(err, &refusal):
			a.Refused = true
			verdict := writeoutcome.Judge(a)
			return Result[struct{}]{}, &Error{Code: c.redact(refusal.Code), Detail: c.redact(refusal.Error()), Status: refusal.Status, Applied: verdict.Applied()}, verdict
		case !a.Cancelled && c.traded && !trace.reached.Load():
			verdict := writeoutcome.Judge(a)
			e := localError("NOT_SIGNED_IN", "the broker did not trade a new listener credential for session "+c.session+" during the call")
			e.Retryable = verdict.Again
			return Result[struct{}]{}, e, verdict
		}
		a.Bytes = trace.bytes()
		verdict := writeoutcome.Judge(a)
		return Result[struct{}]{}, c.problem(ctx, key, a, verdict, Result[struct{}]{}, ""), verdict
	}
	result := Result[struct{}]{Raw: got.body, Status: got.status, Headers: got.header}
	a.Bytes, a.Status, a.Complete = writeoutcome.BytesSome, got.status, got.unread == nil
	var unreadable string
	switch {
	case a.Status/100 == 2 && a.Complete:
		a.KeyTaken = key != "" && keyTaken(got.body)
		if !a.KeyTaken {
			unreadable = readable(got.body)
			a.Unreadable = unreadable != ""
		}
	case a.Status/100 != 2 && a.Complete:
		code := refusalOf(got.body).Code
		a.KeyTaken = a.Status == http.StatusConflict && code == codeKeyTaken
		a.Definite = definiteCodes[code]
	}
	verdict := writeoutcome.Judge(a)
	return result, c.problem(ctx, key, a, verdict, result, unreadable), verdict
}

const codeKeyTaken = "key_taken"

var definiteCodes = map[string]bool{
	listenerwire.CodeStreamFull:          true,
	listenerwire.CodeNotSent:             true,
	listenerwire.CodeListenerStopping:    true,
	listenerwire.CodeRolePassBusy:        true,
	listenerwire.CodeRolePassUnavailable: true,
}

func refusalOf(raw []byte) listenerwire.APIError {
	var answer listenerwire.APIError
	_ = json.Unmarshal(raw, &answer)
	return answer
}

func (c *Caller) problem(ctx context.Context, key string, a writeoutcome.Attempt, verdict writeoutcome.Verdict, result Result[struct{}], unreadable string) *Error {
	if verdict.Outcome == writeoutcome.Done {
		return nil
	}
	e := &Error{Status: a.Status, RequestID: c.redact(requestID(result.Headers)), Applied: verdict.Applied(), Retryable: verdict.Again}
	if verdict.Outcome != writeoutcome.Failed {
		e.IdempotencyKey = key
	}
	switch {
	case verdict.Outcome == writeoutcome.Kept:
		e.Code, e.Detail = "KEPT", "no live session took the message, and the listener keeps it"
		var kept listenerwire.KeptSendResponse
		if json.Unmarshal(result.Raw, &kept) == nil && kept.EventID != "" {
			e.Kept = &kept
		}
	case a.Cancelled && (a.Status == 0 || !a.Complete):
		e.Code, e.Detail, e.cause = "CANCELLED", "the caller cancelled the call before the listener's answer was read", ctx.Err()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			e.Detail = "the call's deadline passed before the listener's answer was read"
		}
	case a.Status == 0:
		e.Code, e.Detail = "TRANSPORT", "the listener did not answer"
	case a.Status/100 == 2 && a.KeyTaken:
		e.Code, e.Detail = "KEY_TAKEN", "another sender's message holds this idempotency key"
	case a.Status/100 == 2 && !a.Complete:
		e.Code, e.Detail = "INVALID_ANSWER", fmt.Sprintf("the listener answered %d, and its answer was cut short", a.Status)
	case a.Status/100 == 2:
		e.Code, e.Detail = "INVALID_ANSWER", unreadable
	default:
		answer := refusalOf(result.Raw)
		if answer.Code == "" {
			answer.Code = fallbackCode(a.Status)
		}
		if answer.Error == "" {
			answer.Error = http.StatusText(a.Status)
		}
		e.Code, e.Detail = c.redact(answer.Code), c.redact(answer.Error)
		for _, field := range answer.Expected {
			e.Expected = append(e.Expected, c.redact(field))
		}
	}
	return e
}

func keyTaken(raw []byte) bool {
	var held listenerwire.SendResponse
	if json.Unmarshal(raw, &held) != nil || !held.Duplicate || held.EventID == "" ||
		held.Source != "" || held.PayloadSummary != "" || held.SourceSession != "" {
		return false
	}
	named := members(raw)
	return named["source"] && named["payload_summary"]
}

func members(raw []byte) map[string]bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return nil
	}
	named := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || d.Decode(&value) != nil {
			return nil
		}
		named[name] = true
	}
	return named
}

func receiptProblem(raw []byte) string {
	var receipt listenerwire.Envelope
	if json.Unmarshal(raw, &receipt) != nil {
		return "the listener's answer could not be read"
	}
	if strings.TrimSpace(receipt.EventID) == "" {
		return "the listener's answer is no receipt of a stored message: it names no event_id"
	}
	return ""
}

func (c *Caller) redact(text string) string { return c.credentials.redact(text) }

func requestID(header http.Header) string { return header.Get("X-Request-Id") }

func fallbackCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "NOT_SIGNED_IN"
	case http.StatusForbidden:
		return "FORBIDDEN"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return "SERVER_LACKS_OPERATION"
	default:
		return "SERVER_REFUSED"
	}
}
