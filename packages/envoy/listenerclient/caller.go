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
// envoysettings.Settings.URL. UserAgent goes on every request, the broker trade's included. Bearer,
// when set, is the credential, and no broker trade is made. Lookup reads the caller's environment
// for the broker route; nil reads nothing. OwnerSession is the session the broker trade names (the
// socket's session, or the detected session); when it is empty the broker client chooses the
// trade's name from Lookup. Managed says the caller runs under a socket or the Go harness: with no
// bearer it sends nothing unless a trade for OwnerSession succeeds. Transport carries the requests;
// nil is http.DefaultTransport. An *http.Transport is copied once, so that the copy's connections
// count the bytes the request wrote; through another RoundTripper, an open connection counts as a
// byte of the request sent.
type Options struct {
	BaseURL      string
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
// context.DeadlineExceeded), and Applied is no unless a write reached the listener (answer_lost).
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
// A call ends in one of these outcomes. Done: a 2xx answer other than 202. Kept: a 202 answer, a
// failure for the caller (code KEPT, Applied "yes"). A definite refusal: a 4xx answer the listener
// gives as final, with its code, expected fields and request id (Applied "no"), or a local check
// that refuses before any request (Applied "no"). Key taken: the listener answers a keyed write
// whose idempotency key another sender's message holds with that message scrubbed of its sender
// and body (the client advertises Envoy-Reads: key-taken for it); that is code KEY_TAKEN, Applied
// "conflict". The same caller reusing its own key gets its earlier message back with duplicate set,
// which is done. Unknown: a write whose request may have reached the listener and whose answer was
// lost, or was a 5xx or 408 after the last attempt (Applied "unknown", with the key to send again).
// No receipt: a 2xx answer to a send or publish that is no listener receipt, because it names no
// event_id or cannot be read, is code INVALID_ANSWER, Applied "answer_lost", with the key, and is
// neither done nor kept.
//
// Each request is a Client's: Client's code builds it with the bearer, sends it and reads its
// answer. The Caller adds its User-Agent and, on a keyed write, the Envoy-Reads header; its own Doer
// adds a traded credential. An answer whose body is cut short is judged by its status, as Client
// judges it, unless the caller's context ended while the body was read: that call is CANCELLED
// with the answer's status, whatever the status, a refusal's or a failure's as a 2xx's.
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

// NewCaller checks the listener URL and settles the credential: the bearer, or a broker trade made now
// (a failed trade is an error, and nothing is sent), or none for a standalone caller with no
// broker route.
func NewCaller(ctx context.Context, o Options) (*Caller, error) {
	base, err := url.Parse(strings.TrimRight(o.BaseURL, "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, localError("INVALID_LISTENER_URL", "the listener address must be an http or https URL without credentials, a query or a fragment")
	}
	c := &Caller{agent: o.UserAgent, credentials: &credentialRecord{}}
	transport, session, traded, err := credentialTransport(ctx, o, c.credentials)
	if err != nil {
		return nil, err
	}
	c.session, c.traded = session, traded
	c.listener = Client{
		URL:   strings.TrimRight(base.String(), "/"),
		Token: o.Bearer,
		HTTP:  &http.Client{Transport: transport, Timeout: attemptBound, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	return c, nil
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
	raw, fault := c.request(ctx, method, path, body, key)
	return decode[T](c, method, key, raw, fault)
}

func decode[T any](c *Caller, method, key string, raw Result[struct{}], fault *Error) (Result[T], error) {
	result := Result[T]{Raw: raw.Raw, Status: raw.Status, Headers: raw.Headers}
	if fault != nil {
		if fault.Code == "KEPT" {
			_ = json.Unmarshal(raw.Raw, &result.Value)
		}
		return result, fault
	}
	if err := json.Unmarshal(raw.Raw, &result.Value); err != nil || bytes.Equal(bytes.TrimSpace(raw.Raw), []byte("null")) {
		e := localError("INVALID_ANSWER", "the listener's answer could not be read")
		e.Status, e.RequestID = raw.Status, c.redact(requestID(raw.Headers))
		if method != http.MethodGet {
			e.Applied, e.IdempotencyKey = AppliedAnswerLost, key
		}
		return result, e
	}
	return result, nil
}

func (c *Caller) request(ctx context.Context, method, path string, body []byte, key string) (Result[struct{}], *Error) {
	const attempts = 2
	var latest Result[struct{}]
	var fault, unknown *Error
	for attempt := 1; ; attempt++ {
		var sent bool
		latest, fault, sent = c.attempt(ctx, method, path, body, key)
		if fault == nil || !fault.Retryable {
			break
		}
		if fault.Applied == AppliedUnknown {
			unknown = fault
		}
		if sent && method != http.MethodGet && key == "" {
			break
		}
		if attempt >= attempts {
			break
		}
		if !pause(ctx) {
			fault = cancelled(method, key, ctx.Err(), false)
			break
		}
	}
	if fault != nil && fault.Code == "CANCELLED" {
		if fault.Applied == AppliedNo && unknown != nil {
			fault.Applied, fault.IdempotencyKey = AppliedUnknown, key
		}
		return latest, fault
	}
	if fault != nil && fault.Applied == AppliedNo && unknown != nil {
		return latest, unknown
	}
	return latest, fault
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

// listenerTrace is what one attempt learns of its connections to the listener: whether the request
// reached the listener's transport, and each connection it got with the bytes written on that
// connection by then.
type listenerTrace struct {
	reached   atomic.Bool
	mu        sync.Mutex
	conns     []*countedConn
	before    []int64
	uncounted bool
}

func (t *listenerTrace) got(conn net.Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	counted := countedOf(conn)
	if counted == nil {
		t.uncounted = true
		return
	}
	t.conns = append(t.conns, counted)
	t.before = append(t.before, counted.written.Load())
}

// sent says whether a byte of the request went out on a connection to the listener. A connection
// whose bytes are not counted counts as a byte sent once it is open. After the round trip returned,
// the counts are final: an HTTP/1 transport ends its write before it reports an error.
func (t *listenerTrace) sent() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.uncounted {
		return true
	}
	for i, conn := range t.conns {
		if conn.written.Load() > t.before[i] {
			return true
		}
	}
	return false
}

// countedOf finds the counting connection under conn, through TLS. An HTTP/2 connection carries
// the frames of other requests, so its count says nothing of one request, and it is not counted.
func countedOf(conn net.Conn) *countedConn {
	for {
		switch c := conn.(type) {
		case *countedConn:
			return c
		case *tls.Conn:
			if c.ConnectionState().NegotiatedProtocol == "h2" {
				return nil
			}
			conn = c.NetConn()
		default:
			return nil
		}
	}
}

// countedConn counts the bytes written on a connection to the listener.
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

// countingTransport is a copy of base, nil being http.DefaultTransport, whose dialed connections
// count the bytes written on them. One copy serves every caller of the same base, so they share its
// idle connections. A base that is not an *http.Transport is returned as it is, and the
// connections of its own DialTLSContext or DialTLS are not counted.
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
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { trace.got(info.Conn) }}))
	}
	return t.base.RoundTrip(r)
}

func (c *Caller) attempt(ctx context.Context, method, path string, body []byte, key string) (Result[struct{}], *Error, bool) {
	var trace listenerTrace
	request, err := c.listener.newRequest(context.WithValue(ctx, traceKey{}, &trace), method, path, body)
	if err != nil {
		return Result[struct{}]{}, localError("INVALID_REQUEST", "the listener request could not be built"), false
	}
	request.GetBody = nil
	if c.agent != "" {
		request.Header.Set("User-Agent", c.agent)
	}
	if key != "" {
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	}
	got, err := c.listener.exchange(request)
	if err != nil && ctx.Err() != nil {
		sent := trace.sent()
		return Result[struct{}]{}, cancelled(method, key, ctx.Err(), sent), sent
	}
	if err != nil && c.traded && !trace.reached.Load() {
		e := localError("NOT_SIGNED_IN", "the broker did not trade a new listener credential for session "+c.session+" during the call")
		e.Retryable = true
		return Result[struct{}]{}, e, false
	}
	if err != nil {
		sent := trace.sent()
		return Result[struct{}]{}, transportFault(method, key, sent), sent
	}
	result := Result[struct{}]{Raw: got.body, Status: got.status, Headers: got.header}
	if got.unread != nil && ctx.Err() != nil {
		e := cancelled(method, key, ctx.Err(), true)
		e.Status, e.RequestID = got.status, c.redact(requestID(got.header))
		return result, e, true
	}
	if got.unread != nil && got.status/100 == 2 {
		e := transportFault(method, key, true)
		if method != http.MethodGet {
			e.Applied, e.Retryable = AppliedAnswerLost, false
		}
		e.Status, e.RequestID = got.status, c.redact(requestID(got.header))
		return result, e, true
	}
	return result, c.classify(method, path, key, result), true
}

func transportFault(method, key string, connected bool) *Error {
	e := localError("TRANSPORT", "the listener did not answer")
	e.Retryable = true
	if method != http.MethodGet && connected {
		e.Applied, e.IdempotencyKey = AppliedUnknown, key
	}
	return e
}

func cancelled(method, key string, cause error, connected bool) *Error {
	detail := "the caller cancelled the call before the listener's answer was read"
	if errors.Is(cause, context.DeadlineExceeded) {
		detail = "the call's deadline passed before the listener's answer was read"
	}
	e := &Error{Code: "CANCELLED", Detail: detail, Applied: AppliedNo, cause: cause}
	if method != http.MethodGet && connected {
		e.Applied, e.IdempotencyKey = AppliedAnswerLost, key
	}
	return e
}

func (c *Caller) classify(method, path, key string, result Result[struct{}]) *Error {
	status := result.Status
	id := c.redact(requestID(result.Headers))
	if status >= 200 && status < 300 {
		if key != "" && keyTaken(result.Raw) {
			return &Error{Code: "KEY_TAKEN", Detail: "another sender's message holds this idempotency key", Applied: AppliedConflict, Status: status, RequestID: id, IdempotencyKey: key}
		}
		if path == sendRoute || path == publishRoute {
			if problem := receiptProblem(result.Raw); problem != "" {
				return &Error{Code: "INVALID_ANSWER", Detail: problem, Applied: AppliedAnswerLost, Status: status, RequestID: id, IdempotencyKey: key}
			}
		}
		if status != http.StatusAccepted {
			return nil
		}
		e := &Error{Code: "KEPT", Detail: "no live session took the message, and the listener keeps it", Applied: AppliedYes, Status: status, RequestID: id, IdempotencyKey: key}
		if path == sendRoute {
			var kept listenerwire.KeptSendResponse
			if json.Unmarshal(result.Raw, &kept) == nil {
				e.Kept = &kept
			}
		}
		return e
	}
	var answer listenerwire.APIError
	_ = json.Unmarshal(result.Raw, &answer)
	if answer.Code == "" {
		answer.Code = fallbackCode(status)
	}
	if answer.Error == "" {
		answer.Error = http.StatusText(status)
	}
	e := &Error{Code: c.redact(answer.Code), Detail: c.redact(answer.Error), Status: status, RequestID: id, Applied: AppliedNo}
	for _, field := range answer.Expected {
		e.Expected = append(e.Expected, c.redact(field))
	}
	e.Retryable = status >= 500 || status == http.StatusRequestTimeout
	if method != http.MethodGet && e.Retryable && !strings.HasPrefix(answer.Error, contracts.MessageNotSentPrefix) {
		e.Applied, e.IdempotencyKey = AppliedUnknown, key
	}
	return e
}

func keyTaken(raw []byte) bool {
	var held listenerwire.SendResponse
	return json.Unmarshal(raw, &held) == nil && held.Duplicate && held.EventID != "" && held.Source == "" && held.SourceSession == "" && held.PayloadSummary == ""
}

func receiptProblem(raw []byte) string {
	var receipt struct {
		EventID string `json:"event_id"`
	}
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
