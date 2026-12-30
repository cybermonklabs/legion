// Package listenerclient calls the Envoy listener using the listener's own wire types.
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
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Options supplies the listener and its credential route. OwnerSession takes precedence over TradeSession.
type Options struct {
	BaseURL      string
	UserAgent    string
	Bearer       string
	Lookup       func(string) string
	OwnerSession string
	TradeSession string
	Managed      bool
	NoRetry      bool
	Transport    http.RoundTripper
}

// String describes the options without credential data.
func (Options) String() string { return "listenerclient.Options" }

// GoString describes the options without credential data.
func (Options) GoString() string { return "listenerclient.Options" }

// Error describes an HTTP refusal or an outcome that could not be confirmed.
type Error struct {
	Code           string
	Detail         string
	Expected       []string
	Status         int
	RequestID      string
	Applied        string
	Retryable      bool
	IdempotencyKey string
}

func (e *Error) Error() string { return fmt.Sprintf("envoy listener: %s: %s", e.Code, e.Detail) }

// Result holds the decoded answer and the unchanged response body.
type Result[T any] struct {
	Value   T
	Raw     []byte
	Status  int
	Headers http.Header
}

// Client keeps a credential scoped to one listener origin.
type Client struct {
	base                   *url.URL
	http                   *http.Client
	agent, bearer, session string
	traded                 bool
	noRetry                bool
}

// String describes the client without credential data.
func (*Client) String() string { return "listenerclient.Client" }

// GoString describes the client without credential data.
func (*Client) GoString() string { return "listenerclient.Client" }

// New validates the listener and preflights a broker trade when no bearer is configured.
func New(ctx context.Context, o Options) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(o.BaseURL, "/"))
	if err != nil || base == nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, localError("INVALID_LISTENER_URL", "the listener address must be an HTTP URL without credentials, a query or a fragment")
	}
	c := &Client{base: base, agent: o.UserAgent, bearer: o.Bearer, noRetry: o.NoRetry}
	transport, session, traded, err := credentialTransport(ctx, o)
	if err != nil {
		return nil, err
	}
	c.session, c.traded = session, traded
	c.http = &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c, nil
}

// CredentialSession is the session named by the broker trade, or empty for a bearer or anonymous call.
func (c *Client) CredentialSession() string { return c.session }

// BroadcastKey derives one deterministic version-5 UUID per recipient from the invocation UUID.
func BroadcastKey(invocationID, session string) (string, error) {
	ns, err := uuid.Parse(invocationID)
	if err != nil {
		return "", localError("INVALID_INVOCATION_ID", "the invocation id must be a UUID")
	}
	return uuid.NewSHA1(ns, []byte(session)).String(), nil
}

func localError(code, detail string) *Error { return &Error{Code: code, Detail: detail, Applied: "no"} }

var keyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

func (c *Client) prepare(message *listenerwire.MessageBody) error {
	message.Source = "agent"
	if message.IdempotencyKey == "" {
		message.IdempotencyKey = uuid.NewString()
	}
	if !keyPattern.MatchString(message.IdempotencyKey) {
		return localError("INVALID_IDEMPOTENCY_KEY", "the idempotency key has an invalid form")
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
		return localError("CREDENTIAL_SESSION_MISMATCH", "the credential's session does not own the request's source session")
	}
	return nil
}

// Send sends one keyed direct message.
func (c *Client) Send(ctx context.Context, body listenerwire.SendRequest) (Result[listenerwire.SendResponse], error) {
	if err := c.prepare(&body.MessageBody); err != nil {
		return Result[listenerwire.SendResponse]{}, err
	}
	return call[listenerwire.SendResponse](ctx, c, http.MethodPost, c.target("/v1/messages/send"), body, body.IdempotencyKey)
}

// Publish publishes one keyed message, retaining the difference between an absent and false Keep.
func (c *Client) Publish(ctx context.Context, body listenerwire.PublishRequest) (Result[listenerwire.PublishResponse], error) {
	if err := c.prepare(&body.MessageBody); err != nil {
		return Result[listenerwire.PublishResponse]{}, err
	}
	return call[listenerwire.PublishResponse](ctx, c, http.MethodPost, c.target("/v1/messages/publish"), body, body.IdempotencyKey)
}

// Subscribe adds topics to the current interest registration.
func (c *Client) Subscribe(ctx context.Context, body listenerwire.SubscribeRequest) (Result[listenerwire.SubscribeResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.SubscribeResponse]{}, err
	}
	return call[listenerwire.SubscribeResponse](ctx, c, http.MethodPost, c.target("/v1/interests/subscribe"), body, "")
}

// Unsubscribe removes topics from the current interest registration.
func (c *Client) Unsubscribe(ctx context.Context, body listenerwire.UnsubscribeRequest) (Result[listenerwire.UnsubscribeResponse], error) {
	if err := c.checkOwner(body.SessionID); err != nil {
		return Result[listenerwire.UnsubscribeResponse]{}, err
	}
	return call[listenerwire.UnsubscribeResponse](ctx, c, http.MethodPost, c.target("/v1/interests/unsubscribe"), body, "")
}

// Interest reads the listener's interest record for a session.
func (c *Client) Interest(ctx context.Context, session string) (Result[listenerwire.InterestRow], error) {
	return call[listenerwire.InterestRow](ctx, c, http.MethodGet, c.target("/v1/interests/"+url.PathEscape(session)), nil, "")
}

// SetRole claims one role for the named session.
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
		body, err = json.Marshal(input)
		if err != nil {
			return Result[T]{}, localError("INVALID_REQUEST", "the listener request could not be encoded")
		}
	}
	raw, fault := c.request(ctx, method, target, body, key)
	result := Result[T]{Raw: raw.Raw, Status: raw.Status, Headers: raw.Headers}
	if fault != nil {
		return result, fault
	}
	if err := json.Unmarshal(raw.Raw, &result.Value); err != nil || bytes.Equal(bytes.TrimSpace(raw.Raw), []byte("null")) {
		e := localError("INVALID_ANSWER", "the listener returned an unreadable answer")
		e.Status, e.RequestID = raw.Status, requestID(raw.Headers)
		if method == http.MethodPost {
			e.Applied, e.IdempotencyKey = "unknown", key
		}
		return result, e
	}
	return result, nil
}

func (c *Client) request(ctx context.Context, method, target string, body []byte, key string) (Result[struct{}], *Error) {
	var latest Result[struct{}]
	var fault *Error
	var unknown *Error
	maxAttempts := 1
	if !c.noRetry && (key != "" || method == http.MethodGet) {
		maxAttempts = 2
	}
	for attempt := range maxAttempts {
		latest, fault = c.attempt(ctx, method, target, body, key)
		if fault == nil || fault.Applied == "yes" || fault.Applied == "conflict" {
			return latest, fault
		}
		if fault.Applied == "unknown" {
			unknown = fault
		}
		if !fault.Retryable || attempt+1 == maxAttempts {
			break
		}
		timer := time.NewTimer(time.Duration(125+rand.IntN(126)) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			break
		}
	}
	if unknown != nil {
		return latest, unknown
	}
	return latest, fault
}

func (c *Client) attempt(ctx context.Context, method, target string, body []byte, key string) (Result[struct{}], *Error) {
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	request, err := http.NewRequestWithContext(traced, method, target, bytes.NewReader(body))
	if err != nil {
		return Result[struct{}]{}, localError("INVALID_REQUEST", "could not build the listener request")
	}
	request.GetBody = nil
	if c.agent != "" {
		request.Header.Set("User-Agent", c.agent)
	}
	if c.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+c.bearer)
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
	result.Raw, err = io.ReadAll(resp.Body)
	if err != nil {
		e := transportFault(method, key, true)
		e.Status, e.RequestID = resp.StatusCode, requestID(resp.Header)
		return result, e
	}
	return result, c.classify(method, key, result)
}

func transportFault(method, key string, connected bool) *Error {
	e := localError("TRANSPORT", "the listener did not answer")
	e.Retryable = true
	if method == http.MethodPost && connected {
		e.Applied, e.IdempotencyKey = "unknown", key
	}
	return e
}

func (c *Client) classify(method, key string, result Result[struct{}]) *Error {
	status := result.Status
	id := requestID(result.Headers)
	if status >= 200 && status < 300 {
		if key != "" {
			var stored listenerwire.SendResponse
			if json.Unmarshal(result.Raw, &stored) == nil && stored.Duplicate && stored.EventID != "" && stored.DedupeKey != "" && stored.Source == "" && stored.PayloadSummary == "" {
				return &Error{Code: "KEY_TAKEN", Detail: "the listener already holds this idempotency key", Applied: "conflict", Status: status, RequestID: id, IdempotencyKey: key}
			}
		}
		if status == http.StatusAccepted {
			return &Error{Code: "KEPT", Detail: "the listener kept the message for later delivery", Applied: "yes", Status: status, RequestID: id, IdempotencyKey: key}
		}
		return nil
	}
	var answer listenerwire.APIError
	_ = json.Unmarshal(result.Raw, &answer)
	if answer.Code == "" {
		answer.Code = fallbackCode(status)
	}
	if answer.Error == "" || c.traded {
		answer.Error = http.StatusText(status)
	}
	e := &Error{Code: c.redact(answer.Code), Detail: c.redact(answer.Error), Status: status, RequestID: c.redact(id), Applied: "no"}
	for _, field := range answer.Expected {
		e.Expected = append(e.Expected, c.redact(field))
	}
	e.Retryable = status >= 500 || status == http.StatusRequestTimeout
	if method == http.MethodPost && e.Retryable {
		e.Applied, e.IdempotencyKey = "unknown", key
	}
	return e
}

func (c *Client) redact(text string) string {
	if c.bearer != "" {
		text = strings.ReplaceAll(text, c.bearer, "[redacted]")
	}
	return text
}

func requestID(header http.Header) string { return header.Get("X-Request-Id") }

func fallbackCode(status int) string {
	switch status {
	case 401:
		return "NOT_SIGNED_IN"
	case 403:
		return "FORBIDDEN"
	case 405, 501:
		return "SERVER_LACKS_OPERATION"
	default:
		return "SERVER_REFUSED"
	}
}
