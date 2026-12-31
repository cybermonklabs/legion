// Package listenerclient is the Go client of the Envoy listener's HTTP API for the envoy command,
// envoy mcp serve and other Go callers. Every request and answer is the listener's own type from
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
//
// The retry schedule is the TypeScript transport's (packages/envoy-client/src/transport.ts, with
// LISTENER_CALL_ATTEMPTS, LISTENER_CALL_TIMEOUT_MS and LISTENER_CALL_RETRY_DELAY_MS of
// packages/contracts/src/envoy-session.ts): at most two attempts of at most 5 s each, and a pause
// drawn at random from 125 to 250 ms between them. A read and a keyed write take the second attempt
// after an answer that may come from a server that did not act (no answer, a 5xx or a 408); an
// unkeyed write takes it only when its first attempt reached nothing, since sending it again could
// act twice. A session read answered 503 with a Retry-After of whole seconds, as a listener whose
// session copy is refilling answers (code refilling), takes its next attempt after that many
// seconds, at most 5, and never past the context, up to three attempts; a third such answer is a
// retryable refusal with Applied "no". The listener's subscribe route merges the topics it names
// into the session's topics, so a subscribe that names one topic adds it and keeps the rest.
package listenerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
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

// Options names the listener and the credential its calls carry.
type Options struct {
	// BaseURL is the listener's URL, envoysettings.Settings.URL.
	BaseURL string
	// UserAgent goes on every request, the broker trade's included.
	UserAgent string
	// Bearer, when set, is the credential, and no broker trade is made.
	Bearer string
	// Lookup reads the caller's environment for the broker route; nil reads nothing.
	Lookup func(string) string
	// OwnerSession is the session the broker trade names (the socket's session, or the detected
	// session). When it is empty the broker client chooses the trade's name from Lookup.
	OwnerSession string
	// Managed says the caller runs under a socket or the Go harness: with no bearer it sends
	// nothing unless a trade for OwnerSession succeeds.
	Managed bool
	// NoRetry makes every call a single attempt.
	NoRetry bool
	// Transport carries the requests; nil is http.DefaultTransport.
	Transport http.RoundTripper
}

// String describes the options without credential data.
func (Options) String() string { return "listenerclient.Options" }

// GoString describes the options without credential data.
func (Options) GoString() string { return "listenerclient.Options" }

// Error is a call that did not end done: a refusal, a kept message, a taken key, or an outcome that
// could not be confirmed. Code is the listener's code, or one of this package's (KEPT, KEY_TAKEN,
// TRANSPORT, INVALID_ANSWER, NOT_SIGNED_IN, FORBIDDEN, SERVER_LACKS_OPERATION, SERVER_REFUSED,
// RATE_LIMITED, CREDENTIAL_SESSION_MISMATCH, INVALID_IDEMPOTENCY_KEY, INVALID_INVOCATION_ID,
// INVALID_LISTENER_URL, INVALID_REQUEST, ALL_NEEDS_ONE_PAGE, INVALID_SESSION_TOTAL, UNPAGED_ANSWER,
// INVALID_SESSION_LINK). RequestID is the answer's X-Request-Id header, which the listener itself
// does not set; a proxy in front of it may. Kept is the 202 answer of a send.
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
}

func (e *Error) Error() string { return fmt.Sprintf("envoy listener: %s: %s", e.Code, e.Detail) }

// Result is one answer: the decoded value, the body as it came, the status and the headers.
type Result[T any] struct {
	Value   T
	Raw     []byte
	Status  int
	Headers http.Header
}

// Client calls one listener with one credential. It is safe for concurrent use.
type Client struct {
	base            *url.URL
	http            *http.Client
	agent, session  string
	traded, noRetry bool
	credentials     *credentialRecord
}

// String describes the client without credential data.
func (*Client) String() string { return "listenerclient.Client" }

// GoString describes the client without credential data.
func (*Client) GoString() string { return "listenerclient.Client" }

const attemptBound = 5 * time.Second

// New checks the listener URL and settles the credential: the bearer, or a broker trade made now
// (a failed trade is an error, and nothing is sent), or none for a standalone caller with no
// broker route.
func New(ctx context.Context, o Options) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(o.BaseURL, "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, localError("INVALID_LISTENER_URL", "the listener address must be an http or https URL without credentials, a query or a fragment")
	}
	c := &Client{base: base, agent: o.UserAgent, noRetry: o.NoRetry, credentials: &credentialRecord{}}
	transport, session, traded, err := credentialTransport(ctx, o, c.credentials)
	if err != nil {
		return nil, err
	}
	c.session, c.traded = session, traded
	c.http = &http.Client{Transport: transport, Timeout: attemptBound, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c, nil
}

// CredentialSession is the session the broker trade named, or empty for a bearer or no
// credential.
func (c *Client) CredentialSession() string { return c.session }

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

func (c *Client) prepare(message *listenerwire.MessageBody) error {
	message.Source = "agent"
	if message.IdempotencyKey == "" {
		message.IdempotencyKey = uuid.NewString()
	}
	if !keyPattern.MatchString(message.IdempotencyKey) {
		return localError("INVALID_IDEMPOTENCY_KEY", "the idempotency key must match "+contracts.IdempotencyKeyPattern)
	}
	return c.checkOwner(message.SourceSession)
}

func (c *Client) checkOwner(source string) error {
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

const sendRoute = "/v1/messages/send"

// Send sends one direct message (POST /v1/messages/send) with source "agent" and an idempotency
// key (a random one when the request has none).
func (c *Client) Send(ctx context.Context, body listenerwire.SendRequest) (Result[listenerwire.SendResponse], error) {
	if err := c.prepare(&body.MessageBody); err != nil {
		return Result[listenerwire.SendResponse]{}, err
	}
	return call[listenerwire.SendResponse](ctx, c, http.MethodPost, c.target(sendRoute), body, body.IdempotencyKey)
}

// Publish publishes one message to a topic (POST /v1/messages/publish), as Send does. A nil Keep
// sends no keep key.
func (c *Client) Publish(ctx context.Context, body listenerwire.PublishRequest) (Result[listenerwire.PublishResponse], error) {
	if err := c.prepare(&body.MessageBody); err != nil {
		return Result[listenerwire.PublishResponse]{}, err
	}
	return call[listenerwire.PublishResponse](ctx, c, http.MethodPost, c.target("/v1/messages/publish"), body, body.IdempotencyKey)
}

// Subscribe adds the named topics to the session's topics (POST /v1/interests/subscribe).
func (c *Client) Subscribe(ctx context.Context, body listenerwire.SubscribeRequest) (Result[listenerwire.SubscribeResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.SubscribeResponse]{}, err
	}
	return call[listenerwire.SubscribeResponse](ctx, c, http.MethodPost, c.target("/v1/interests/subscribe"), body, "")
}

// Unsubscribe removes the named topics, or every topic when it names none (POST
// /v1/interests/unsubscribe).
func (c *Client) Unsubscribe(ctx context.Context, body listenerwire.UnsubscribeRequest) (Result[listenerwire.UnsubscribeResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.UnsubscribeResponse]{}, err
	}
	return call[listenerwire.UnsubscribeResponse](ctx, c, http.MethodPost, c.target("/v1/interests/unsubscribe"), body, "")
}

// Interest reads a session's interest record (GET /v1/interests/<session>).
func (c *Client) Interest(ctx context.Context, session string) (Result[listenerwire.InterestRow], error) {
	return call[listenerwire.InterestRow](ctx, c, http.MethodGet, c.target("/v1/interests/"+url.PathEscape(session)), nil, "")
}

// SetRole claims a role for a session (POST /v1/roles/set).
func (c *Client) SetRole(ctx context.Context, body listenerwire.RoleSetRequest) (Result[listenerwire.RoleSetResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.RoleSetResponse]{}, err
	}
	return call[listenerwire.RoleSetResponse](ctx, c, http.MethodPost, c.target("/v1/roles/set"), body, "")
}

func (c *Client) target(path string) string { return strings.TrimRight(c.base.String(), "/") + path }

func call[T any](ctx context.Context, c *Client, method, target string, input any, key string) (Result[T], error) {
	var body []byte
	if input != nil {
		var err error
		if body, err = json.Marshal(input); err != nil {
			return Result[T]{}, localError("INVALID_REQUEST", "the listener request could not be encoded")
		}
	}
	raw, fault := c.request(ctx, method, target, body, key, shortPause, 0)
	return decode[T](c, method, key, raw, fault)
}

func decode[T any](c *Client, method, key string, raw Result[struct{}], fault *Error) (Result[T], error) {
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

// request makes at most two attempts, or up to refills attempts while the listener answers that
// its session copy is refilling.
func (c *Client) request(ctx context.Context, method, target string, body []byte, key string, wait func(Result[struct{}]) time.Duration, refills int) (Result[struct{}], *Error) {
	attempts := 2
	if c.noRetry {
		attempts, refills = 1, 0
	}
	var latest Result[struct{}]
	var fault, unknown *Error
	for attempt := 1; ; attempt++ {
		latest, fault = c.attempt(ctx, method, target, body, key)
		if fault == nil || !fault.Retryable {
			break
		}
		if fault.Applied == AppliedUnknown {
			unknown = fault
			if method != http.MethodGet && key == "" {
				break
			}
		}
		limit := attempts
		if fault.Code == codeRefilling {
			limit = max(limit, refills)
		}
		if attempt >= limit || !pause(ctx, wait(latest)) {
			break
		}
	}
	if fault != nil && fault.Applied == AppliedNo && unknown != nil {
		return latest, unknown
	}
	return latest, fault
}

func shortPause(Result[struct{}]) time.Duration {
	return time.Duration(125+rand.IntN(126)) * time.Millisecond
}

const (
	maxRetryAfter       = 5 * time.Second
	sessionReadAttempts = 3
	codeRefilling       = "refilling"
)

func retryAfterPause(latest Result[struct{}]) time.Duration {
	if latest.Status == http.StatusServiceUnavailable {
		seconds, err := strconv.Atoi(strings.TrimSpace(latest.Headers.Get("Retry-After")))
		if err == nil && seconds >= 0 {
			return min(time.Duration(seconds)*time.Second, maxRetryAfter)
		}
	}
	return shortPause(latest)
}

func pause(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Client) attempt(ctx context.Context, method, target string, body []byte, key string) (Result[struct{}], *Error) {
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	request, err := http.NewRequestWithContext(traced, method, target, bytes.NewReader(body))
	if err != nil {
		return Result[struct{}]{}, localError("INVALID_REQUEST", "the listener request could not be built")
	}
	request.GetBody = nil
	if c.agent != "" {
		request.Header.Set("User-Agent", c.agent)
	}
	if len(body) > 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	}
	resp, err := c.http.Do(request)
	if err != nil {
		return Result[struct{}]{}, transportFault(method, key, connected.Load())
	}
	defer resp.Body.Close()
	result := Result[struct{}]{Status: resp.StatusCode, Headers: resp.Header}
	if result.Raw, err = io.ReadAll(resp.Body); err != nil {
		e := transportFault(method, key, true)
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && method != http.MethodGet {
			e.Applied, e.Retryable = AppliedAnswerLost, false
		}
		e.Status, e.RequestID = resp.StatusCode, c.redact(requestID(resp.Header))
		return result, e
	}
	return result, c.classify(method, target, key, result)
}

func transportFault(method, key string, connected bool) *Error {
	e := localError("TRANSPORT", "the listener did not answer")
	e.Retryable = true
	if method != http.MethodGet && connected {
		e.Applied, e.IdempotencyKey = AppliedUnknown, key
	}
	return e
}

func (c *Client) classify(method, target, key string, result Result[struct{}]) *Error {
	status := result.Status
	id := c.redact(requestID(result.Headers))
	if status >= 200 && status < 300 {
		if key != "" && keyTaken(result.Raw) {
			return &Error{Code: "KEY_TAKEN", Detail: "another sender's message holds this idempotency key", Applied: AppliedConflict, Status: status, RequestID: id, IdempotencyKey: key}
		}
		if status != http.StatusAccepted {
			return nil
		}
		e := &Error{Code: "KEPT", Detail: "no live session took the message, and the listener keeps it", Applied: AppliedYes, Status: status, RequestID: id, IdempotencyKey: key}
		if strings.HasSuffix(target, sendRoute) {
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

func (c *Client) redact(text string) string { return c.credentials.redact(text) }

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
