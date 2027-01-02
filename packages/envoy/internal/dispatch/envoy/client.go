// Package envoy is how Dispatch reads Envoy's sessions and sends to them (Directory). Client does it
// over the listener's HTTP control API (cmd/listener/api.go). It calls the listener through
// listenerclient.Client, so every body it sends and every answer it reads is the listener's own type,
// and adds what is Dispatch's: its identity at the listener, the window of a call, and the errors in
// listener_errors.go. Direct takes the reads of sessions and the ends of follows from Envoy's public interfaces.
// It also holds Dispatch's sender to Envoy's role service (RoleSender), the one place that uses the
// names of that service's contract.
package envoy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerconn"
	"github.com/sjawhar/envoy/listenerwire"
)

//carry:part listener_errors.go

//carry:part session_reads.go

//carry:part sends.go

//carry:part session_reads.go

//carry:part sends.go

// Client reads live session metadata from the Envoy listener.
type Client struct {
	baseURL         string
	apiToken        string
	identity        listenerIdentity
	httpClient      *http.Client
	window          time.Duration
	clock           clock.Clock
	callDeadline    clock.Deadline
	logger          *slog.Logger
	sessionCopyForm subjectnames.SessionCopyForm
}

// CallWindow is the window every listener call gets. A send that misses it is
// ErrReceiptTimeout rather than a plain failure, because the envelope may already be published.
// It is exported because a test whose server runs on a fake clock moves that clock past the
// window to make a call miss it (api's comment delivery tests), and a test that holds a call at
// its stand-in listener derives what it may hold from it.
const CallWindow = 5 * time.Second

// ErrCallWindow reports a listener call its window ended (CallWindow, what WithTimeout names, or
// the end WithCallDeadline names): the call's error wraps it beside the request's own error, so it
// is still context.DeadlineExceeded and a net.Error whose Timeout is true, as an end of
// http.Client.Timeout was. A call the caller's own context ended is not ErrCallWindow, so a caller
// tells its own bound's end from the window's.
var ErrCallWindow = errors.New("envoy listener call window ended")

type callWindowError struct {
	err    error
	window string
}

func (e callWindowError) Error() string {
	return fmt.Sprintf("%v (%v: %s)", e.err, ErrCallWindow, e.window)
}

func (e callWindowError) Unwrap() []error { return []error{e.err, ErrCallWindow} }

// RefusalLogFields is the window that ended the call, which is Dispatch's own bound and holds none
// of the listener's text (apirefusal.LogFields).
func (e callWindowError) RefusalLogFields() []any { return []any{"call_window", e.window} }

type windowNamed struct {
	error
	window string
}

func (e windowNamed) Unwrap() error { return e.error }

// RefusalLogFields is the window that ended the call, as callWindowError gives it.
func (e windowNamed) RefusalLogFields() []any { return []any{"call_window", e.window} }

func undecoded(what string, err error) error {
	failure := keepCanceled(fmt.Errorf("%w: decode %s: %v", ErrUnavailable, what, err), err)
	var ended callWindowError
	if errors.As(err, &ended) {
		return windowNamed{error: failure, window: ended.window}
	}
	return failure
}

// Timeout is true: the window is a timeout, as http.Client.Timeout's end was (net.Error).
func (e callWindowError) Timeout() bool { return true }

// Temporary is true, as net/http's own timeout errors report it (net.Error).
func (e callWindowError) Temporary() bool { return true }

func (c *Client) windowEnded(err error, ctx, parent context.Context) error {
	if err == nil || err == io.EOF || !c.windowPassed(ctx, parent) || parent.Err() != nil {
		return err
	}
	window := c.window.String()
	if !c.callDeadline.IsZero() {
		window = "the end " + c.callDeadline.String()
	}
	return callWindowError{err: err, window: window}
}

func (c *Client) windowPassed(ctx, parent context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	end, bounded := ctx.Deadline()
	if !bounded {
		return false
	}
	if callerEnd, ok := parent.Deadline(); ok && !callerEnd.After(end) {
		return false
	}
	return !c.clock.Now().Before(end)
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout replaces the window every listener call gets. Tests use it to exercise a receipt
// timeout without waiting out the production window. A row moved to wait on its fact calls
// WithCallDeadline instead, and WithTimeout goes with its last caller. A client given both arms
// WithCallDeadline's end, whichever option comes last: that end is the moment the row's own waits
// give up, so a shorter window would end a call the row still waits on, and the order of a
// client's options then changes nothing.
func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.window = timeout }
}

// WithClock sets the clock every listener call's window runs on. Without it the window is the
// real clock's; a test passes a clocktest.Fake and moves it past the window, so a listener that
// went quiet is a receipt timeout at the moment the test chooses.
func WithClock(clock clock.Clock) Option {
	return func(c *Client) { c.clock = clock }
}

// WithCallDeadline ends every listener call's window at deadline instead of CallWindow (or
// WithTimeout's window) after the call began, on the client's clock; the zero deadline leaves the
// window, which is what a deployment runs. A test that holds a call at its stand-in listener gives
// the moment its own waits give up (testwait.GiveUpAt), or no end under -timeout 0, whose waits
// have none.
func WithCallDeadline(deadline clock.Deadline) Option {
	return func(c *Client) { c.callDeadline = deadline }
}

// WithToken sets the bearer every listener call sends (cmd/dispatch: ENVOY_TOKEN). Without it, or
// with an empty token, a call sends no Authorization header.
func WithToken(token string) Option {
	return func(c *Client) { c.apiToken = token }
}

// WithAccountTokenFile makes every listener call present Dispatch's own identity (cmd/dispatch:
// ENVOY_ACCOUNT_TOKEN_FILE): the projected Kubernetes service-account token the kubelet writes into
// the file at path for the listener's audience and rewrites before it expires. The client holds the
// token as ciphertoken.AccountToken does, at most 30 seconds, and presents none within 10 seconds
// of its own exp, so a token the kubelet did not rewrite in time is never sent to earn a 401. A
// call whose token could not be read, or that the listener answered 401, reads the file again and
// is made once more (listenerCall.Do). It is presented in WithToken's bearer's place, which is then
// presented only on a call that is no send (a read, an unsubscribe) and whose account token the
// listener did not take on two tries, and it is what lets a send carry the source dispatch and its
// role mark (SendInput.Role): a client with none of it, WithGoogleIdentity and WithMintedIdentity
// makes no send (ErrNoListenerIdentity).
func WithAccountTokenFile(path string) Option {
	return func(c *Client) {
		c.identity = fileIdentity{ciphertoken.NewAccountToken(config.DispatchAccountTokenFileEnvVar, path)}
	}
}

// WithGoogleIdentity makes every listener call present Dispatch's own identity as the service
// account of the Google Cloud machine it runs on (cmd/dispatch: ENVOY_ACCOUNT_GOOGLE_AUDIENCE): an
// identity token for audience, the listener's ENVOY_OIDC_GOOGLE_AUDIENCE, which the metadata server
// mints (googleidentity.Token) and the client holds as it holds the token of WithAccountTokenFile
// (ciphertoken.GoogleAccount), and drops when the listener refuses it (listenerCall.Do). A mint that
// failed is that call's failure (ErrAccountToken), which the delivery tries again; whether the
// machine has a metadata server at all is decided at Dispatch's start (CheckGoogleIdentity). It,
// WithAccountTokenFile and WithMintedIdentity are one identity each; cmd/dispatch refuses two at
// once.
func WithGoogleIdentity(audience string) Option {
	return func(c *Client) { c.identity = ciphertoken.NewGoogleAccount(audience) }
}

// MintedIdentity is the Google service account whose identity token Dispatch presents to the
// listener (cmd/dispatch: ENVOY_ACCOUNT_ID_TOKEN_ACCOUNT and ENVOY_ACCOUNT_ID_TOKEN_AUDIENCE):
// Account, minted for Audience, the listener's ENVOY_OIDC_GOOGLE_AUDIENCE, at IAM Credentials at
// IAMCredentialsURL (empty: Google's own). The zero value names none.
type MintedIdentity struct {
	Account           string
	Audience          string
	IAMCredentialsURL string
}

// Named reports whether it names an account.
func (m MintedIdentity) Named() bool { return m.Account != "" }

// WithMintedIdentity makes every listener call present Dispatch's own identity as the service
// account identity names: an identity token with its email for identity.Audience, which IAM
// Credentials' generateIdToken mints with the access token of the machine Dispatch runs on
// (cipherclient.AccountIdentity, the one place Envoy mints a named account's token), so that
// machine's account must be allowed to mint for that account. The client holds the token as it
// holds the token of WithGoogleIdentity (ciphertoken.GoogleAccount), and drops it when the
// listener refuses it. A mint that failed is that call's failure (ErrAccountToken). It,
// WithAccountTokenFile and WithGoogleIdentity are one identity each; cmd/dispatch refuses two at
// once.
func WithMintedIdentity(identity MintedIdentity) Option {
	return func(c *Client) {
		account := ciphertoken.NewGoogleAccount(identity.Audience)
		account.ServiceAccount, account.IAMCredentialsURL = identity.Account, identity.IAMCredentialsURL
		c.identity = account
	}
}

// WithSessionCopyForm configures whether Send names a project on each send so the listener stores
// the copy on Dispatch's own per-session form (subjectnames.SessionCopyForm.SendProject).
func WithSessionCopyForm(form subjectnames.SessionCopyForm) Option {
	return func(c *Client) { c.sessionCopyForm = form }
}

// New returns a client for an Envoy listener's HTTP control API. It sends through an HTTP client on
// a transport of its own (listenerTransport) that keeps listenerIdleConnections idle connections to
// the listener, each for listenerconn.ClientIdleLimit.
// That transport is built once every option has run, so its timeouts are the final window.
func New(baseURL string, options ...Option) *Client {
	client := &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		window:  CallWindow,
		clock:   clock.Real(),
	}
	for _, option := range options {
		option(client)
	}
	if client.httpClient == nil {
		client.httpClient = &http.Client{Transport: client.listenerTransport()}
	}
	if client.logger == nil {
		client.logger = slog.Default()
	}
	return client
}

const listenerIdleConnections = 32

const defaultDialKeepAlive = 30 * time.Second

func (c *Client) listenerTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = listenerIdleConnections
	transport.IdleConnTimeout = listenerconn.ClientIdleLimit
	transport.DialContext = c.listenerDialer().DialContext
	transport.TLSHandshakeTimeout = c.window
	transport.ResponseHeaderTimeout = c.window
	c.afterTimeouts(transport)
	return transport
}

func (c *Client) listenerDialer() *net.Dialer {
	return &net.Dialer{Timeout: c.window, KeepAlive: defaultDialKeepAlive}
}

func (c *Client) roundTrip(request *http.Request) (*http.Response, error) {
	parent := request.Context()
	ctx, cancel := c.callDeadline.WithTimeout(c.clock, parent, c.window)
	response, err := c.httpClient.Do(request.WithContext(ctx))
	if err != nil {
		err = c.windowEnded(err, ctx, parent)
		cancel()
		return nil, err
	}
	response.Body = windowedBody{ReadCloser: response.Body, client: c, ctx: ctx, parent: parent, cancel: cancel}
	return response, nil
}

type windowedBody struct {
	io.ReadCloser
	client      *Client
	ctx, parent context.Context
	cancel      context.CancelFunc
}

func (b windowedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	return n, b.client.windowEnded(err, b.ctx, b.parent)
}

func (b windowedBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

type listenerCall struct {
	client        *Client
	method, path  string
	answers       string
	identityAlone bool
	limitPassed   func() bool
	prepare       func(*http.Request)
	transport     func(error) error
	sent          bool
}

func (c *Client) newCall(method, path string) *listenerCall {
	route := method + " " + path
	return &listenerCall{
		client: c, method: method, path: path, answers: route + " response",
		transport: func(err error) error {
			return unreachable(keepCanceled(fmt.Errorf("%w: %s: %v", ErrUnavailable, route, err), err))
		},
	}
}

func (call *listenerCall) listener() *listenerclient.Client {
	return &listenerclient.Client{URL: call.client.baseURL, HTTP: call}
}

func (call *listenerCall) ask(ctx context.Context, query string, body, answer any) (int, *listenerclient.Refusal, error) {
	status, err := call.listener().Call(ctx, call.method, call.path+query, body, answer)
	refusal, err := call.outcome(err)
	return status, refusal, err
}

func (call *listenerCall) outcome(err error) (*listenerclient.Refusal, error) {
	var refusal *listenerclient.Refusal
	if errors.As(err, &refusal) {
		return refusal, nil
	}
	var unread *listenerclient.UnreadError
	if errors.As(err, &unread) {
		return nil, undecoded(call.answers, unread.Err)
	}
	if err != nil && !call.sent {
		return nil, keepCanceled(fmt.Errorf("%w: %v", ErrUnavailable, err), err)
	}
	return nil, err
}

// Do makes the call's request on Dispatch's identity, again where the listener did not take or
// could not check it, and last on the shared token where the call allows that credential.
func (call *listenerCall) Do(request *http.Request) (*http.Response, error) {
	call.sent = true
	c, ctx := call.client, request.Context()
	route := call.method + " " + call.path
	began := c.clock.Now()
	try := func(shared bool) (*http.Response, error) {
		request := request.Clone(ctx)
		if request.GetBody != nil {
			body, err := request.GetBody()
			if err != nil {
				return nil, err
			}
			request.Body = body
		}
		if call.prepare != nil {
			call.prepare(request)
		}
		if err := c.authorize(request, shared); err != nil {
			return nil, fmt.Errorf("%s: %w", route, err)
		}
		if call.limitPassed != nil && call.limitPassed() {
			return nil, ErrSendLimit
		}
		response, err := c.roundTrip(request)
		if err != nil {
			cause := c.transportCause(err)
			if ended, ok := cause.(callWindowError); ok {
				return nil, windowNamed{error: call.transport(cause), window: ended.window}
			}
			return nil, call.transport(cause)
		}
		return response, nil
	}
	tryIdentity := func() (*http.Response, error) {
		for {
			response, err := try(false)
			if !c.presentsIdentity() {
				return response, err
			}
			wait, unchecked := identityUnchecked(response, err)
			if !unchecked || wait >= c.window-c.clock.Now().Sub(began) {
				return response, err
			}
			if c.clock.Sleep(ctx, wait) != nil {
				return response, err
			}
			closeBody(response)
		}
	}
	response, err := tryIdentity()
	if !c.presentsIdentity() || !identityNotTaken(response, err) {
		return response, err
	}
	closeBody(response)
	c.identity.Forget()
	if response, err = tryIdentity(); !identityNotTaken(response, err) {
		return response, err
	}
	if call.identityAlone || c.apiToken == "" {
		c.logger.Error("dispatch: the Envoy listener did not take Dispatch's identity token on two tries, so the call is not made on any other credential",
			"route", route, "identity_alone", call.identityAlone, "refusal", identityRefusal(response, err))
		return response, err
	}
	closeBody(response)
	c.logger.Warn("dispatch: the Envoy listener did not take Dispatch's identity token on two tries, so the call is made again on the shared token",
		"route", route, "refusal", identityRefusal(response, err))
	return try(true)
}

const identityUncheckedBodyLimit = 64 << 10

func identityUnchecked(response *http.Response, err error) (time.Duration, bool) {
	if err != nil || response.StatusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	seconds, parseErr := strconv.Atoi(response.Header.Get("Retry-After"))
	if parseErr != nil || seconds < 1 {
		return 0, false
	}
	read, readErr := io.ReadAll(io.LimitReader(response.Body, identityUncheckedBodyLimit))
	_ = response.Body.Close()
	if readErr != nil {
		response.Body = io.NopCloser(io.MultiReader(bytes.NewReader(read), failedRead{err: readErr}))
		return 0, false
	}
	response.Body = io.NopCloser(bytes.NewReader(read))
	var body listenerwire.APIError
	if json.Unmarshal(read, &body) != nil || body.Code != listenerwire.CodeIdentityUnchecked {
		return 0, false
	}
	if int64(seconds) > math.MaxInt64/int64(time.Second) {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(seconds) * time.Second, true
}

type failedRead struct{ err error }

func (r failedRead) Read([]byte) (int, error) { return 0, r.err }

func (c *Client) transportCause(err error) error {
	if window, ok := err.(callWindowError); ok {
		return callWindowError{err: redact.Cause(window.err, c.baseURL), window: window.window}
	}
	return redact.Cause(err, c.baseURL)
}

func identityNotTaken(response *http.Response, err error) bool {
	return errors.Is(err, ErrAccountToken) && !errors.Is(err, context.Canceled) || (err == nil && response.StatusCode == http.StatusUnauthorized)
}

func identityRefusal(response *http.Response, err error) string {
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("the listener answered %d", response.StatusCode)
}

func closeBody(response *http.Response) {
	if response != nil {
		_ = response.Body.Close()
	}
}

//carry:part session_reads.go

//carry:part interests.go

//carry:part session_reads.go

//carry:part session_moves.go

//carry:part session_reads.go

func (c *Client) get(ctx context.Context, path, query string, answer any) (*listenerclient.Refusal, error) {
	_, refusal, err := c.newCall(http.MethodGet, path).ask(ctx, query, nil, answer)
	return refusal, err
}

//carry:part listener_errors.go

//carry:part sends.go

//carry:part listener_errors.go
