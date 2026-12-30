// Package envoy is Dispatch's client for the Envoy listener's HTTP control API
// (cmd/listener/api.go). Every body it sends and every answer it reads is the listener's own
// type (listenerwire), never a copy of one.
package envoy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerconn"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// ErrUnavailable reports that the Envoy listener could not serve a request.
var ErrUnavailable = errors.New("envoy listener unavailable")

// ErrUnreachable marks the ErrUnavailable failures no listener answered: the request found no
// connection, lost it, or ran out of time before an answer, or a listener outage status came back
// (listenerwire.Outage: a 408, a 429, a 5xx but 500) - a gateway in front of a listener that is
// gone, a listener behind its starting gate (cmd/listener/starting_gate.go startingGate), a proxy
// that did not take the request in time or that limits how often it is asked. Those are what a
// listener being replaced or overloaded gives for a few seconds, so asking again a little later
// may be answered. Every other ErrUnavailable - a status the listener chose, such as the 401 it
// gives a token it refuses or the 500 of a record it cannot decode, or an answer that does not
// decode - is the listener's own answer, which asking again only repeats. An ErrUnreachable
// failure is ErrUnavailable too, with the same text, so a caller that asks only
// errors.Is(err, ErrUnavailable) reads it exactly as before.
var ErrUnreachable = errors.New("envoy listener unreachable")

type unreachableError struct{ error }

func (unreachableError) Is(target error) bool { return target == ErrUnreachable }

func (e unreachableError) Unwrap() error { return e.error }

func unreachable(err error) error { return unreachableError{err} }

func unavailableStatus(code int, err error) error {
	if listenerwire.Outage(code) {
		return unreachable(err)
	}
	return err
}

// ErrReceiptTimeout reports a send the listener never answered within the client's window.
// The message may have landed: the listener publishes the envelope, or keeps a role's copy,
// before it answers (cmd/listener/api.go), so the agent may already hold it. ErrStoreUnconfirmed
// reports the same uncertainty when the listener did answer 503 maybe_stored: the publish's
// acknowledgement did not arrive in time, or the connection's loss took it. Only the two delivery
// paths return ErrReceiptTimeout (Send, PublishToRole); a resolution lookup that times out sent
// nothing.
var ErrReceiptTimeout = errors.New("envoy listener did not answer the send in time")

// ErrSendLimit reports a send whose deadline passed before its next HTTP request started.
var ErrSendLimit = errors.New("envoy listener send limit passed before the request started")

// ErrNotFound reports that the listener has no record of the requested session.
var ErrNotFound = errors.New("envoy listener: session not found")

// ErrNoRoleHolder reports the listener's own answer to a role lookup that no live session holds the
// role: a 404 whose refusal names no claim (roleholder.Unclaimed) or a holder that has lapsed and
// that this client did not resolve to a record (roleholder.HolderLapsed). Every such error matches
// it under errors.Is and reads as the listener's own reason. It is the one decided "nobody" a role
// lookup answers: a status the listener chose otherwise - a 500 for a claim record it cannot read -
// and every ErrUnavailable say nothing about who holds the role.
var ErrNoRoleHolder = errors.New("envoy listener: no live session holds the role")

type roleRefusalError struct {
	kind      error
	reason    string
	answering bool
}

func (e roleRefusalError) Error() string        { return e.reason }
func (e roleRefusalError) Is(target error) bool { return target == e.kind }

// RoleAnswers reports whether err is Role's ErrNoRoleHolder whose refusal said that the role
// token's project last stated its Legion daemon answers for its stopped agents
// (listenerwire.RoleRefusal.Answering): a publish for the role is then handed to that daemon or
// kept for the role's first holder (PublishToRole) rather than refused. It is false for every
// other error, and for the refusal of a listener that hands nothing off - an edge listener, one
// that predates the field - which leaves the field out.
func RoleAnswers(err error) bool {
	var refusal roleRefusalError
	return errors.As(err, &refusal) && refusal.kind == ErrNoRoleHolder && refusal.answering
}

type lookupNotFoundError struct{ handoff bool }

func (lookupNotFoundError) Error() string { return ErrNotFound.Error() }

func (lookupNotFoundError) Is(target error) bool { return target == ErrNotFound }

// HandsOff reports whether err is SessionIncludingStopped's ErrNotFound whose refusal said that a
// send to the session would now be handed to its Legion daemon rather than refused
// (listenerwire.NoLiveSessionRefusal.Handoff). It is false for every other error, a 400 or a 413
// and a 404 whose body does not decode among them, and for the refusal of a listener that hands
// nothing off - an edge listener, one that predates the field - which leaves the field out.
func HandsOff(err error) bool {
	var notFound lookupNotFoundError
	return errors.As(err, &notFound) && notFound.handoff
}

// ErrRoleNotKept reports the listener's 404 to a send marked with a role (SendInput.Role) that
// kept nothing (listenerwire.CodeRoleNotKept): the role's claim no longer named the send's target,
// no session holds the role live and no Legion daemon took the message, and the send names no
// source session, so a kept copy would have ended with no word to anyone. The listener raised the
// role's wake report, so a released pod may claim the role again, and a send made again then
// reaches it. Every such error matches it under errors.Is and reads as the listener's own reason,
// which the delivery attempt records.
var ErrRoleNotKept = errors.New("envoy listener: a send for a role no session holds live was not kept")

// ErrTooLarge reports the listener's 413 to a send or a role publish: the message leaves too little room
// under the message bus's max payload, or its request is past what the listener reads. Send and
// PublishToRole then send the frame's stand-in once under the same key, so a caller that gets it knows
// that the stand-in was refused too. It reads as the listener's own reason, which the delivery attempt
// records.
var ErrTooLarge = errors.New("envoy listener: the message is too large")

type tooLargeError struct{ text string }

func (e tooLargeError) Error() string { return e.text }

func (e tooLargeError) Is(target error) bool { return target == ErrTooLarge }

type noSessionError struct{ text string }

func (e noSessionError) Error() string { return e.text }

func (e noSessionError) Is(target error) bool { return target == ErrNotFound }

// ErrRefilling reports a list read (Sessions, SessionsByID, ListInterests) the listener refused
// because its copy of the bucket cannot be served yet: it has not completed a read of the bucket,
// or has not followed it for longer than its stale bound (cmd/listener writeListRefilling). It is
// not ErrUnavailable: the listener answered, and said exactly that a list from it now could be
// missing a live agent, so a caller says "refilling" rather than "unreachable", and never reads
// it as an empty list. Every *RefillingError matches it under errors.Is; errors.As reaches the
// RefillingError for the Retry-After the listener sent.
var ErrRefilling = errors.New("envoy listener: the agent list is refilling")

const listenerRefillingCode = "refilling"

// RefillingError is ErrRefilling as one list read met it.
type RefillingError struct {
	RetryAfter string
	route      string
	reason     string
}

func (e *RefillingError) Error() string {
	return fmt.Sprintf("%v: %s returned %d: %s", ErrRefilling, e.route, http.StatusServiceUnavailable, e.reason)
}

// Is makes every RefillingError match ErrRefilling.
func (e *RefillingError) Is(target error) bool { return target == ErrRefilling }

// Session states, as the listener computes them from a registration record's own age
// (packages/envoy/internal/session's StateOf): a session is live, unresponsive or gone, and a
// row's absence from a list is never what says so. StateUnresponsive is a session past the
// listener's live window and inside its gone horizon: it is stalled, not dead, so it keeps its
// role and issue claims, a message sent to it is stored for it, and nothing starts a
// replacement for it (dispatch://INFRA-392).
//
// StateStopped is a fourth answer, which only SessionIncludingStopped gives.
const (
	StateLive         = "live"
	StateUnresponsive = "unresponsive"
	StateGone         = "gone"
	StateStopped      = "stopped"
)

const includeUnresponsive = "?include=" + StateUnresponsive

const includeUnresponsiveAndStopped = includeUnresponsive + "," + StateStopped

// SendStateConnected and SendStateStopped are two of the three values a send's answer puts in
// `state` (cmd/listener, sendHandler), beside the recipient_state the registry's age gives.
// Connected means the session's relay subscriber answered the listener's probe or kept silent;
// stopped means no subscriber holds the session, or the listener knows it only by its record, so
// the message is stored for the session's own consumer and reaches it when it runs again. The
// third, no_receiver, means the probe passed but the session advertises no delivery mode, as a
// Claude Code terminal does while no mod is connected to it; that answer names no
// recipient_state. Only a send whose payload names no delivery mode can get it, and Dispatch
// reads it as it reads connected: only stopped is queued.
const (
	SendStateConnected = "connected"
	SendStateStopped   = "stopped"
)

// Session is Dispatch's reading of one Envoy listener session, live, unresponsive or, on
// SessionIncludingStopped's answer alone, stopped. It is built from the listener's own answers,
// listenerwire.SessionInfo for a registry read or the list (sessionOf) and listenerwire.RoleHolder
// for a role lookup (Role), and keeps what Dispatch uses of them. Its JSON names are Dispatch's:
// its route roster stores the rows (api/issue_route_status.go) and GET /api/v1/agents answers them.
type Session struct {
	SessionID    string                  `json:"session_id"`
	Title        string                  `json:"title"`
	Dir          string                  `json:"dir"`
	MachineID    string                  `json:"machine_id"`
	Host         string                  `json:"host"`
	MachineLabel string                  `json:"machine_label,omitempty"`
	TmuxPlace    *listenerwire.TmuxPlace `json:"tmux_place,omitempty"`
	Roles        []string                `json:"roles"`
	Capabilities []string                `json:"capabilities"`
	LastSeen     int64                   `json:"last_seen"`
	State        string                  `json:"state"`
}

func (s *Session) normalize(sessionID string) {
	if s.SessionID == "" {
		s.SessionID = sessionID
	}
	if s.Roles == nil {
		s.Roles = []string{}
	}
	if s.Capabilities == nil {
		s.Capabilities = []string{}
	}
	if s.State == "" {
		s.State = StateLive
	}
}

func sessionOf(info listenerwire.SessionInfo, sessionID string) Session {
	session := Session{
		SessionID:    info.SessionID,
		Title:        info.Title,
		Dir:          info.Dir,
		MachineID:    info.MachineID,
		Host:         info.Host,
		MachineLabel: info.MachineLabel,
		TmuxPlace:    info.TmuxPlace,
		Roles:        info.Roles,
		Capabilities: info.Capabilities,
		LastSeen:     info.LastSeen,
		State:        string(info.State),
	}
	session.normalize(sessionID)
	return session
}

// SendInput is a targeted Dispatch delivery through the listener. Project is the event's project,
// empty for no project; the client's SessionCopyForm chooses whether the send names it.
// LimitPassed, when non-nil, is asked after identity acquisition before each request starts;
// the caller judges the limit on its own clock, without cancelling a request already started.
type SendInput struct {
	TargetSession          string
	Message                string
	Payload                json.RawMessage
	IdempotencyKey         string
	Urgency                string
	ExpectsReply           contracts.ExpectsReply
	ConnectedOnly          bool
	DirectSend             *listenerwire.DirectSend
	Role                   string
	Project                string
	ControllerDelivery     string
	GuardAutomaticDelivery bool
	LimitPassed            func() bool
}

// SendResult identifies the listener envelope emitted for a successful delivery. Duplicate
// reports that the stream already held this message, so it stored nothing new; the publish still
// reached the agent's subject. What recognises that repeat, and for how long, is stated on
// DELIVERY_DUPLICATE_WINDOW_MS in @legion/contracts (contracts.DeliveryDuplicateWindow here). The
// envelope id then names the copy the stream holds under the same key where the listener is of
// this release, which may be an earlier attempt's or another sender's (whose text the answer
// leaves out, listenerwire.ReadsKeyTaken), and the envelope it built for the repeat, which
// JetStream discarded, where it is older; the answer does not say which, so a caller reads no
// envelope id from a duplicate.
//
// State is what the target was when the listener stored the message: SendStateConnected,
// SendStateStopped, or the listener's no_receiver for a running session that advertises no
// delivery mode. A listener that predates the field answers none, which reads as a connected
// target. A send for a role that the listener kept on the role's kept lane, because the role's
// claim named another session than the target when the send arrived, answers no State, and
// EnvelopeID names the copy the lane holds: the message reaches the session that holds the role,
// live, through the lane's walk, and the delivery records it sent like any other.
type SendResult struct {
	EnvelopeID string
	Recipient  string
	Duplicate  bool
	State      string
	Kept       bool
}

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

// EndedWindow is the window err's call ended at, its duration or the end WithCallDeadline set,
// where err holds the call's window error, or is a request's transport failure whose wording
// dropped it, which windowNamed carries, as a read's and an unsubscribe's do. A window that ends
// while a response body is read, which its caller formats with %v, is not read back. It is
// Dispatch's own bound, so a refusal may name it, where the call's error may carry the listener's
// text.
func EndedWindow(err error) (string, bool) {
	var named windowNamed
	if errors.As(err, &named) {
		return named.window, true
	}
	var ended callWindowError
	if errors.As(err, &ended) {
		return ended.window, true
	}
	return "", false
}

type windowNamed struct {
	error
	window string
}

func (e windowNamed) Unwrap() error { return e.error }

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

// WithHTTPClient sets the HTTP client every listener call is sent through, in place of the one New
// builds on its own transport (listenerTransport), which is what a deployment runs; given it, New
// builds no transport. A test passes one whose transport sees each request's context.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.httpClient = httpClient }
}

// WithAccountTokenFile makes every listener call present Dispatch's own identity (cmd/dispatch:
// ENVOY_ACCOUNT_TOKEN_FILE): the projected Kubernetes service-account token the kubelet writes into
// the file at path for the listener's audience and rewrites before it expires. Each call reads the
// file when it is made, so the call after a rotation presents the new token, and judges the token
// by its own exp before presenting it, so a token the kubelet did not rewrite in time is never
// sent to earn a 401 (accountTokenFromFile). A call whose token could not be read, or that the
// listener answered 401, reads the file again and is made once more (do). It is presented in
// WithToken's bearer's place, which is then presented only on a call that is no send (a read, an
// unsubscribe) and whose account token the listener did not take on two tries, and it is what
// lets a send carry the source dispatch and its role mark (SendInput.Role): a client with neither
// it nor WithGoogleIdentity makes no send (ErrNoListenerIdentity).
func WithAccountTokenFile(path string) Option {
	return func(c *Client) { c.identity = tokenFile(path) }
}

// WithGoogleIdentity makes every listener call present Dispatch's own identity as the service
// account of the Google Cloud machine it runs on (cmd/dispatch: ENVOY_ACCOUNT_GOOGLE_AUDIENCE): an
// identity token for audience, the listener's ENVOY_OIDC_GOOGLE_AUDIENCE, which the metadata server
// mints (googleidentity.Token) and the client keeps until shortly before its own exp, and drops
// when the listener refuses it (do). A mint that failed is that call's failure (ErrAccountToken),
// which the delivery tries again; whether the machine has a metadata server at all is decided at
// Dispatch's start (CheckGoogleIdentity). It and WithAccountTokenFile are one identity each;
// cmd/dispatch refuses both at once.
func WithGoogleIdentity(audience string) Option {
	return func(c *Client) { c.identity = &googleIdentity{audience: audience} }
}

// WithLogger names the logger the client writes its lines to, slog.Default() when none is named.
func WithLogger(logger *slog.Logger) Option {
	return func(c *Client) { c.logger = logger }
}

// WithSessionCopyForm configures whether Send names a project on each send so the listener stores
// the copy on Dispatch's own per-session form (subjectnames.SessionCopyForm.SendProject).
func WithSessionCopyForm(form subjectnames.SessionCopyForm) Option {
	return func(c *Client) { c.sessionCopyForm = form }
}

// New returns a client for an Envoy listener's HTTP control API. Unless WithHTTPClient names an
// HTTP client, it builds its own, on a transport of its own (listenerTransport) that keeps
// listenerIdleConnections idle connections to the listener, each for listenerconn.ClientIdleLimit.
// That transport is built once every option has run, so its timeouts read the final window, clock and
// call deadline.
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
	if c.clock != clock.Real() || !c.callDeadline.IsZero() {
		return transport
	}
	transport.DialContext = (&net.Dialer{Timeout: c.window, KeepAlive: defaultDialKeepAlive}).DialContext
	transport.TLSHandshakeTimeout = c.window
	transport.ResponseHeaderTimeout = c.window
	return transport
}

func (c *Client) roundTrip(request *http.Request) (*http.Response, error) {
	parent := request.Context()
	ctx, cancel := c.callDeadline.WithTimeout(c.clock, parent, c.window)
	client := c.httpClient
	if strings.HasSuffix(request.URL.Path, searchSendRoute) || strings.HasSuffix(request.URL.Path, "/historical-mail-position") {
		direct := *client
		direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &direct
	}
	response, err := client.Do(request.WithContext(ctx))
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

func (c *Client) do(ctx context.Context, route string, identityAlone bool, limitPassed func() bool, build func() (*http.Request, error), transport func(error) error) (*http.Response, error) {
	began := c.clock.Now()
	try := func(shared bool) (*http.Response, error) {
		request, err := build()
		if err != nil {
			return nil, err
		}
		if err := c.authorize(request, shared); err != nil {
			return nil, fmt.Errorf("%s: %w", route, err)
		}
		if limitPassed != nil && limitPassed() {
			return nil, ErrSendLimit
		}
		response, err := c.roundTrip(request)
		if err != nil {
			cause := c.transportCause(err)
			if ended, ok := cause.(callWindowError); ok {
				return nil, windowNamed{error: transport(cause), window: ended.window}
			}
			return nil, transport(cause)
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
	c.identity.forget()
	if response, err = tryIdentity(); !identityNotTaken(response, err) {
		return response, err
	}
	if identityAlone || c.apiToken == "" {
		c.logger.Error("dispatch: the Envoy listener did not take Dispatch's identity token on two tries, so the call is not made on any other credential",
			"route", route, "identity_alone", identityAlone, "refusal", identityRefusal(response, err))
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
	return errors.Is(err, ErrAccountToken) || (err == nil && response.StatusCode == http.StatusUnauthorized)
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

// Sessions returns every session the listener holds a registration for, live and unresponsive
// alike, each carrying its own State; ErrRefilling (a *RefillingError) while the listener
// refuses the list as refilling, or ErrUnavailable. A caller tests each row's State, never its
// membership of the list: a list without the unresponsive rows reads every stalled session as
// ended, which is the whole of dispatch://INFRA-392.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	rows, err := c.listSessions(ctx, includeUnresponsive)
	if err != nil {
		return nil, err
	}
	sessions := make([]Session, len(rows))
	for index, row := range rows {
		sessions[index] = sessionOf(row, row.SessionID)
	}
	return sessions, nil
}

// SessionsByID returns the sessions of ids the listener holds a registration for, live and
// unresponsive alike, each carrying its own State, read with GET /v1/sessions?ids= in groups of
// at most listenerwire.MaxSessionQueryIDs ids, the most one read of the listener takes, in the
// order each answer lists them. It asks nothing for no ids. A listener that ignores ids= answers
// its whole list, sessions the read did not ask for among them: such an answer is refused as
// ErrUnavailable, logged at Error naming the route, the first session not asked for and how many
// the read asked for, so no caller takes a session it did not ask about for one it did. Its other
// failures are Sessions'.
func (c *Client) SessionsByID(ctx context.Context, ids []string) ([]Session, error) {
	const route = "GET /v1/sessions"
	sessions := make([]Session, 0, len(ids))
	for group := range slices.Chunk(ids, listenerwire.MaxSessionQueryIDs) {
		rows, err := c.listSessions(ctx, "?ids="+url.QueryEscape(strings.Join(group, ","))+"&"+strings.TrimPrefix(includeUnresponsive, "?"))
		if err != nil {
			return nil, err
		}
		asked := make(map[string]struct{}, len(group))
		for _, id := range group {
			asked[id] = struct{}{}
		}
		for _, row := range rows {
			if _, ok := asked[row.SessionID]; !ok {
				c.logger.Error("dispatch: the Envoy listener answered a session the sessions read did not ask for, so the answer is refused",
					"route", route, "session", row.SessionID, "asked", len(group))
				return nil, fmt.Errorf("%w: %s answered a session the read did not ask for among its %d ids",
					ErrUnavailable, route, len(group))
			}
			sessions = append(sessions, sessionOf(row, row.SessionID))
		}
	}
	return sessions, nil
}

func (c *Client) listSessions(ctx context.Context, query string) ([]listenerwire.SessionInfo, error) {
	const route = "/v1/sessions"
	response, err := c.get(ctx, route, query)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, listFailure(response, "GET "+route)
	}
	var rows []listenerwire.SessionInfo
	if err := json.NewDecoder(response.Body).Decode(&rows); err != nil {
		return nil, fmt.Errorf("%w: decode GET %s response: %v", ErrUnavailable, route, err)
	}
	return rows, nil
}

// ListInterests returns persisted topic subscriptions, live or not. An empty subject asks for
// every row. A non-empty subject asks the listener for the rows with a topic that delivers a
// message published on subject, each narrowed to those topics, but older listeners return every
// row whole. Its failures are Sessions'.
func (c *Client) ListInterests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	const route = "/v1/interests/"
	query := ""
	if subject != "" {
		query = "?subject=" + url.QueryEscape(subject)
	}
	response, err := c.get(ctx, route, query)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, listFailure(response, "GET "+route)
	}

	var interests []listenerwire.InterestRow
	if err := json.NewDecoder(response.Body).Decode(&interests); err != nil {
		return nil, fmt.Errorf("%w: decode GET %s response: %v", ErrUnavailable, route, err)
	}
	if interests == nil {
		interests = []listenerwire.InterestRow{}
	}
	for index := range interests {
		if interests[index].Topics == nil {
			interests[index].Topics = []string{}
		}
	}
	return interests, nil
}

// Interest returns one session's persisted topic subscriptions, or ErrNotFound if the listener
// holds no interest record for it: a 404, or a session id the listener refuses as a KV key (a 400
// for one outside nats.go's key alphabet or holding an empty token, a 413 for one too long), under
// which no read finds a record. A subscriber removal names whatever id the dashboard listed, and
// the listener lists an interest a direct bucket write stored under such a key until an operator
// purges it. A non-empty subject asks for the record's topics that deliver a message published on
// subject, by the rule of ListInterests, and the record then answers no topic where none does; an
// older listener answers every topic whole.
func (c *Client) Interest(ctx context.Context, sessionID, subject string) (listenerwire.InterestRow, error) {
	route := "/v1/interests/" + url.PathEscape(sessionID)
	query := ""
	if subject != "" {
		query = "?subject=" + url.QueryEscape(subject)
	}
	response, err := c.get(ctx, route, query)
	if err != nil {
		return listenerwire.InterestRow{}, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return listenerwire.InterestRow{}, ErrNotFound
	default:
		return listenerwire.InterestRow{}, unavailableGetStatus(response, route)
	}

	var interest listenerwire.InterestRow
	if err := json.NewDecoder(response.Body).Decode(&interest); err != nil {
		return listenerwire.InterestRow{}, fmt.Errorf("%w: decode GET %s response: %v", ErrUnavailable, route, err)
	}
	if interest.Topics == nil {
		interest.Topics = []string{}
	}
	return interest, nil
}

// Unsubscribe removes topics from a session's persisted interests and
// returns the topics the listener actually removed. The asker goes nowhere: the listener's route
// has no field for it.
func (c *Client) Unsubscribe(ctx context.Context, sessionID string, topics []string, _ Asker) ([]string, error) {
	body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: sessionID, Topics: topics})
	if err != nil {
		return nil, fmt.Errorf("encode POST /v1/interests/unsubscribe body: %w", err)
	}
	const route = "POST /v1/interests/unsubscribe"
	response, err := c.do(ctx, route, false, nil, func() (*http.Request, error) {
		request, err := http.NewRequestWithContext(
			ctx, http.MethodPost, c.baseURL+"/v1/interests/unsubscribe", bytes.NewReader(body),
		)
		if err != nil {
			return nil, fmt.Errorf("%w: build %s request: %v", ErrUnavailable, route, err)
		}
		request.Header.Set("Content-Type", "application/json")
		return request, nil
	}, func(err error) error {
		return unreachable(fmt.Errorf("%w: %s: %v", ErrUnavailable, route, err))
	})
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, unavailableStatus(response.StatusCode,
			fmt.Errorf("%w: POST /v1/interests/unsubscribe returned %d", ErrUnavailable, response.StatusCode))
	}

	var decoded listenerwire.UnsubscribeResponse
	if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		return nil, fmt.Errorf("%w: decode POST /v1/interests/unsubscribe response: %v", ErrUnavailable, err)
	}
	if decoded.Removed == nil {
		decoded.Removed = []string{}
	}
	return decoded.Removed, nil
}

// Role resolves a role's holder and returns its current session metadata, read from the role
// answer (listenerwire.RoleHolder). A role answer names the holder's state as holder_state rather
// than state, and a holder that is only unresponsive still holds the role: the caller delivers to
// it and the message waits for it. Only a holder the listener has no live claim for at all is the
// 404 whose reason is one of the listener's no-holder reasons, which matches ErrNoRoleHolder so a
// caller can tell it from a read that failed, and carries the refusal's answering, which
// RoleAnswers reads.
//
// The listener answers an unresponsive holder either way, and both are resolved here. A 200
// naming it holder_state unresponsive is read as it stands. The 404 the lookup route writes for
// it (reason holder_lapsed, holder_state unresponsive, claim_released false) says the role
// cannot be reached right now and that its claim still stands, which is not the same as the role
// having no holder: that holder is read through the session route, which answers an unresponsive
// record like any other, so the delivery still resolves to it and its frame is stored until it
// answers again (lapsedRoleHolder).
func (c *Client) Role(ctx context.Context, role string) (Session, error) {
	route := "/v1/roles/" + url.PathEscape(role)
	response, err := c.get(ctx, route, includeUnresponsive)
	if err != nil {
		return Session{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return c.lapsedRoleHolder(ctx, response)
	}
	var answer listenerwire.RoleHolder
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return Session{}, fmt.Errorf("%w: decode GET %s response: %v", ErrUnavailable, route, err)
	}
	holder := Session{
		SessionID:    answer.Holder,
		Title:        answer.Title,
		Dir:          answer.Dir,
		MachineID:    answer.MachineID,
		Host:         answer.Host,
		Roles:        []string{role},
		Capabilities: answer.Capabilities,
		State:        string(answer.HolderState),
	}
	if answer.LastSeen != nil {
		holder.LastSeen = *answer.LastSeen
	}
	holder.normalize(answer.Holder)
	return holder, nil
}

func (c *Client) lapsedRoleHolder(ctx context.Context, response *http.Response) (Session, error) {
	var refusal listenerwire.RoleRefusal
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
		return Session{}, listenerRefusal(response, "")
	}
	if refusal.Holder != "" && refusal.HolderState == StateUnresponsive {
		holder, err := c.Session(ctx, refusal.Holder)
		if err == nil {
			return holder, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return Session{}, err
		}
	}
	err := listenerRefusal(response, refusal.Error)
	if roleholder.IsNoHolderReason(string(refusal.Reason)) && !errors.Is(err, ErrUnavailable) {
		return Session{}, roleRefusalError{kind: ErrNoRoleHolder, reason: err.Error(), answering: refusal.Answering}
	}
	return Session{}, err
}

// Successors returns what the listener answers for the sessions that replaced sessionID
// (listenerwire.SessionSuccessors, GET /v1/sessions/<session_id>/successors): the sessions whose
// claims named it as the session they replace, to which the listener copies what it had not
// read, sorted, none for a session nobody replaced, and the principal each of them and sessionID
// last registered as. A transport failure, a 5xx and a listener outage (listenerwire.Outage: a
// 408, a 429, a 5xx but 500) are ErrUnavailable, carrying the listener's reason, and
// ErrUnreachable too where nothing answered or the status came from in front of the listener
// (unavailableGetStatus): who replaced the session was not read, so a proxy's 408 or 429 reads
// as "ask again" rather than as "nobody replaced that session". A body that does not decode is
// ErrUnavailable as well. Any other status is the listener's own answer that it names no
// successor, an error that is not ErrUnavailable: a listener that predates the route answers its
// GET 405 through the session delete route, and that listener copies no message to a successor.
func (c *Client) Successors(ctx context.Context, sessionID string) (listenerwire.SessionSuccessors, error) {
	route := "/v1/sessions/" + url.PathEscape(sessionID) + "/successors"
	response, err := c.get(ctx, route, "")
	if err != nil {
		return listenerwire.SessionSuccessors{}, err
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusOK:
	case listenerwire.Outage(response.StatusCode) || response.StatusCode >= http.StatusInternalServerError:
		return listenerwire.SessionSuccessors{}, unavailableGetStatus(response, route)
	default:
		return listenerwire.SessionSuccessors{}, fmt.Errorf("envoy listener: GET %s returned %d: it names no successor", route, response.StatusCode)
	}
	var answer listenerwire.SessionSuccessors
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return listenerwire.SessionSuccessors{}, fmt.Errorf("%w: decode GET %s response: %v", ErrUnavailable, route, err)
	}
	return answer, nil
}

// HistoricalMailPosition asks the full listener for a verdict bound to this request and original.
func (c *Client) HistoricalMailPosition(ctx context.Context, session string, request listenerwire.HistoricalMailPositionRequest) (listenerwire.HistoricalMailPosition, error) {
	var position listenerwire.HistoricalMailPosition
	if c == nil || !c.presentsIdentity() {
		return position, ErrNoListenerIdentity
	}
	request.Nonce = rand.Text()
	route := strings.Replace(listenerwire.HistoricalMailPositionRoute, "{session}", url.PathEscape(session), 1)
	response, err := c.post(ctx, route, nil, request)
	if err != nil {
		return position, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return position, fmt.Errorf("%w: historical mailbox position returned %d", ErrUnavailable, response.StatusCode)
	}
	const maxProofSize = 4096
	proof, err := io.ReadAll(io.LimitReader(response.Body, maxProofSize+1))
	if err != nil || len(proof) > maxProofSize || json.Unmarshal(proof, &position) != nil ||
		position.Request != request || position.Consumer == "" || position.ConsumerCreatedAt.IsZero() || position.SelectionRevision == nil {
		return listenerwire.HistoricalMailPosition{}, fmt.Errorf("%w: invalid historical mailbox position proof", ErrUnavailable)
	}
	switch position.Verdict {
	case listenerwire.HistoricalMailPending, listenerwire.HistoricalMailSettled, listenerwire.HistoricalMailIndeterminate:
		return position, nil
	default:
		return listenerwire.HistoricalMailPosition{}, fmt.Errorf("%w: unknown historical mailbox position verdict", ErrUnavailable)
	}
}

// Session returns one session's listener metadata, whatever its state, or ErrNotFound if the
// listener holds no record of it: a 404, or a session id the listener refuses as a KV key (a
// 400 for one outside nats.go's key alphabet or holding an empty token, a 413 for one too
// long), under which no session can have registered. Those three are "no record" rather than a
// failure because a key the bucket cannot hold names nothing a read could ever find, so a
// caller waiting on that session may stop waiting.
//
// This is the authoritative read a write makes about one session, and it answers the record's
// own State: an unresponsive session is a 200 like any other, and only the state says whether
// that session has ended. A caller asks here rather than scanning Sessions, because that list
// is answered from the listener's in-memory cache alone: a session whose cache entry is still
// being refilled is absent from the list while its record is there to be read, and a missing
// row cannot tell the two apart. A session the listener knows only by its known-session record,
// one that is not running, is ErrNotFound here (SessionIncludingStopped reads it). Every other
// status, a body that does not decode and a transport failure alike are ErrUnavailable carrying
// the listener's own reason, so a read the message bus did not answer reads as "ask again", never
// as "that session is gone"; only a transport failure and a listener outage (listenerwire.Outage:
// a 408, a 429, a 5xx but 500) are also ErrUnreachable, because a status the listener chose - a
// 401 for a token it refuses, say - is its answer and asking again repeats it.
func (c *Client) Session(ctx context.Context, sessionID string) (Session, error) {
	return c.readSession(ctx, sessionID, includeUnresponsive)
}

// SessionIncludingStopped is Session widened by one answer: a session the listener's registry
// holds no entry for, or one past its gone horizon, whose known-session record it still holds
// comes back as that record, with State StateStopped and the Title, Capabilities and LastSeen
// it holds, rather than as ErrNotFound. It carries no Dir, MachineID, Host, TmuxPlace or Roles:
// the record holds none, and a session that is not running has no address to be reached at, so
// a caller that needs one of those needs a running session.
//
// A delivery reads this one, and so does the subscriber list for a session with an open unsubscribe
// request; nothing else does. The listener takes a message for a stopped
// session it knows, stores it for the session's own consumer and hands it over when that session
// runs again, so refusing such a session here would throw a person's message away for a session
// that is only suspended. StateStopped is never a registry state: Session, Sessions and Role
// never answer it, so an issue claim's holder liveness (issue_claim.go), the route roster and
// role resolution (lapsedRoleHolder) never read a stopped session as one that holds anything. A
// session the listener holds neither an entry nor a record of is still ErrNotFound, which is
// what "no live session <id>" is recorded for, unless the listener's refusal says a send to it
// would now be handed to its Legion daemon (HandsOff). Every other answer, and every failure, is
// exactly Session's.
func (c *Client) SessionIncludingStopped(ctx context.Context, sessionID string) (Session, error) {
	return c.readSession(ctx, sessionID, includeUnresponsiveAndStopped)
}

// LiveMoveRegistration reads the leader's evidence for a move. A 404 gives no live evidence;
// an unanswered read is not a 404 and cannot trigger a stopped-owner lookup.
func (c *Client) LiveMoveRegistration(ctx context.Context, sessionID string) (listenerwire.LiveMoveRegistration, error) {
	route := "/v1/registry/" + url.PathEscape(sessionID)
	response, err := c.get(ctx, route, "?view="+listenerwire.LiveMoveRegistrationView)
	if err != nil {
		return listenerwire.LiveMoveRegistration{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return listenerwire.LiveMoveRegistration{}, ErrNotFound
	}
	if response.StatusCode != http.StatusOK {
		return listenerwire.LiveMoveRegistration{}, unavailableGetStatus(response, route)
	}
	var registration listenerwire.LiveMoveRegistration
	if err := json.NewDecoder(response.Body).Decode(&registration); err != nil {
		return listenerwire.LiveMoveRegistration{}, fmt.Errorf("%w: decode live move registration: %v", ErrUnavailable, err)
	}
	if registration.SessionID == sessionID && registration.RegistrationPrincipal != "" {
		return registration, nil
	}
	return listenerwire.LiveMoveRegistration{}, fmt.Errorf("%w: invalid live move registration", ErrUnavailable)
}

// StoppedMoveOwner reads the owner only for a first assignment after the live record is gone.
// Never use it to prove a live registration for a reservation.
func (c *Client) StoppedMoveOwner(ctx context.Context, sessionID string) (listenerwire.StoppedMoveOwner, error) {
	route := "/v1/registry/" + url.PathEscape(sessionID)
	response, err := c.get(ctx, route, "?view="+listenerwire.StoppedMoveOwnerView)
	if err != nil {
		return listenerwire.StoppedMoveOwner{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return listenerwire.StoppedMoveOwner{}, ErrNotFound
	}
	if response.StatusCode != http.StatusOK {
		return listenerwire.StoppedMoveOwner{}, unavailableGetStatus(response, route)
	}
	var owner listenerwire.StoppedMoveOwner
	if err := json.NewDecoder(response.Body).Decode(&owner); err != nil {
		return listenerwire.StoppedMoveOwner{}, fmt.Errorf("%w: decode stopped move owner: %v", ErrUnavailable, err)
	}
	if owner.SessionID != sessionID || (owner.NonPerson && owner.Unsupported) ||
		(owner.Person != "") == (owner.NonPerson || owner.Unsupported) {
		return listenerwire.StoppedMoveOwner{}, fmt.Errorf("%w: ambiguous stopped move owner", ErrUnavailable)
	}
	return owner, nil
}

// SessionPlugin reads plugin telemetry without adding fields to the session roster.
func (c *Client) SessionPlugin(ctx context.Context, sessionID string) (plugin, version string, err error) {
	info, err := c.readSessionInfo(ctx, sessionID, includeUnresponsive)
	return info.Plugin, info.PluginVersion, err
}

func (c *Client) readSession(ctx context.Context, sessionID, include string) (Session, error) {
	info, err := c.readSessionInfo(ctx, sessionID, include)
	if err != nil {
		return Session{}, err
	}
	return sessionOf(info, sessionID), nil
}

func (c *Client) readSessionInfo(ctx context.Context, sessionID, include string) (listenerwire.SessionInfo, error) {
	route := "/v1/registry/" + url.PathEscape(sessionID)
	response, err := c.get(ctx, route, include)
	if err != nil {
		return listenerwire.SessionInfo{}, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		var refusal listenerwire.NoLiveSessionRefusal
		if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
			return listenerwire.SessionInfo{}, lookupNotFoundError{}
		}
		return listenerwire.SessionInfo{}, lookupNotFoundError{handoff: refusal.Handoff}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return listenerwire.SessionInfo{}, ErrNotFound
	default:
		return listenerwire.SessionInfo{}, unavailableGetStatus(response, route)
	}

	var info listenerwire.SessionInfo
	if err := json.NewDecoder(response.Body).Decode(&info); err != nil {
		return listenerwire.SessionInfo{}, fmt.Errorf("%w: decode GET %s response: %v", ErrUnavailable, route, err)
	}
	return info, nil
}

func (c *Client) get(ctx context.Context, route, query string) (*http.Response, error) {
	return c.do(ctx, "GET "+route, false, nil, func() (*http.Request, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+route+query, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: build GET %s request: %v", ErrUnavailable, route, err)
		}
		return request, nil
	}, func(err error) error {
		return unreachable(fmt.Errorf("%w: GET %s: %v", ErrUnavailable, route, err))
	})
}

func unavailableGetStatus(response *http.Response, route string) error {
	var failure listenerwire.APIError
	if err := json.NewDecoder(response.Body).Decode(&failure); err == nil && failure.Error != "" {
		return unavailableStatus(response.StatusCode,
			fmt.Errorf("%w: GET %s returned %d: %s", ErrUnavailable, route, response.StatusCode, failure.Error))
	}
	return unavailableStatus(response.StatusCode,
		fmt.Errorf("%w: GET %s returned %d", ErrUnavailable, route, response.StatusCode))
}

func deliveryBody(source, text string, payload *string, key, urgency string, expectsReply contracts.ExpectsReply) (listenerwire.MessageBody, error) {
	body := listenerwire.MessageBody{Source: source, Message: text, Payload: payload, IdempotencyKey: key}
	if urgency != "" {
		body.Urgency = &urgency
	}
	if expectsReply != contracts.ExpectsReplyUnset {
		encoded, err := json.Marshal(expectsReply)
		if err != nil {
			return listenerwire.MessageBody{}, err
		}
		body.ExpectsReply = encoded
	}
	return body, nil
}

const (
	sendRoute                  = "/v1/messages/send"
	searchSendRoute            = "/v1/messages/send/search-v1"
	publishRoute               = "/v1/messages/publish"
	searchSendCapabilityHeader = "Envoy-Search-Send"
)

const sendSource = "dispatch"

// EnvelopeMessage is the message the listener's send route stores for input
// (contracts.AgentSendEnvelope): from Dispatch, with the frame as its payload whole, an empty one
// included, and the delivery's urgency and expects_reply. Send writes its body from it, and
// Dispatch's own queued copy of a send for a session no store of the listener's holds is built
// from it, so the copy carries what the send would have.
func (input SendInput) EnvelopeMessage() contracts.Message {
	payload := string(input.Payload)
	return contracts.Message{
		Source:       sendSource,
		Text:         input.Message,
		Payload:      &payload,
		Urgency:      input.Urgency,
		ExpectsReply: input.ExpectsReply,
	}
}

// Send delivers a Dispatch frame to an already-resolved session. The answer says what that
// session was when the listener stored the message: connected, or stopped and stored for its own
// consumer (SendResult). A send that set ConnectedOnly and met a stopped session is refused
// instead, 409 with the listener's reason "the session is stopped", which arrives here as that
// reason alone (listenerResponseError). Every 404 whose body names the listener's reason, but a
// marked send's that kept nothing (below), is an error carrying that text that matches
// ErrNotFound (noSessionError): for a send with no role mark, the listener holds no live session
// under the target, knows no record of it and handed the message to no daemon. A send for a role
// (SendInput.Role) gets that 404 for the same reason and in the same words: the route reads the
// role's claim first, and goes on to the target, and to its 404, only when the claim names the
// target; a claim naming another session, or none, is the route's 200 for a send it handed to the
// role's daemon, its 202 for one it kept, or, where no session holds the role live, no daemon
// took the send and the send names no source session, its 404 with the code role_not_kept
// (listenerwire.CodeRoleNotKept), which is ErrRoleNotKept and never ErrNotFound. A 404 whose body
// names no reason is ErrUnavailable, and no other refusal matches ErrNotFound. A send for a role
// that the listener kept for the role's next holder is its 202, which names the kept copy
// (keptSend).
//
// Every send carries the source dispatch (sendSource), and a send for a role its role mark, which
// the listener takes from Dispatch's own identity alone, so every send is made on that identity
// and never on the shared token (do, identityAlone): a send the listener's authentication refused
// on two tries fails here, naming the send, and the delivery records it. A client that presents no
// identity (neither WithAccountTokenFile nor WithGoogleIdentity) refuses every send before any
// listener call (ErrNoListenerIdentity, logged at Error): the listener refuses the source dispatch
// from every other credential, and a send for a role made unmarked would not reach the session
// that takes the role from the target.
//
// A send that the listener refuses for its size (ErrTooLarge) goes out once more with the frame's
// stand-in as its payload (model.StandInFrame), under the same key.
func (c *Client) Send(ctx context.Context, input SendInput) (SendResult, error) {
	sent, err := c.send(ctx, input)
	if !errors.Is(err, ErrTooLarge) {
		return sent, err
	}
	c.warnStandIn(input.described(), input.IdempotencyKey, err)
	input.Payload = standInPayload(input.Payload)
	return c.send(ctx, input)
}

func (c *Client) send(ctx context.Context, input SendInput) (SendResult, error) {
	message := input.EnvelopeMessage()
	body, err := deliveryBody(message.Source, message.Text, message.Payload, input.IdempotencyKey, message.Urgency, message.ExpectsReply)
	if err != nil {
		return SendResult{}, fmt.Errorf("encode POST %s body: %w", sendRoute, err)
	}
	if !c.presentsIdentity() {
		err := fmt.Errorf("%w (%s)", ErrNoListenerIdentity, input.described())
		c.logger.Error("dispatch: a send is refused: this Dispatch presents no identity to the Envoy listener",
			"target_session", input.TargetSession, "role", input.Role, "error", err.Error())
		return SendResult{}, err
	}
	if !contracts.IsDispatchDeliveryClass(input.ControllerDelivery) {
		return SendResult{}, fmt.Errorf("Dispatch send to %s with key %q has invalid controller_delivery %q",
			input.TargetSession, input.IdempotencyKey, input.ControllerDelivery)
	}
	search := input.ControllerDelivery == contracts.ControllerDeliverySearch
	automatic := search || input.ControllerDelivery == contracts.ControllerDeliveryRoutine
	if automatic {
		body.Handoff = new(false)
	}
	guarded := automatic && input.GuardAutomaticDelivery
	route := sendRoute
	if search {
		route = searchSendRoute
	}
	response, err := c.post(ctx, route, input.LimitPassed, listenerwire.SendRequest{
		MessageBody:            body,
		TargetSession:          input.TargetSession,
		ConnectedOnly:          input.ConnectedOnly,
		DirectSend:             input.DirectSend,
		Role:                   input.Role,
		Project:                c.sessionCopyForm.SendProject(input.Project),
		ControllerDelivery:     input.ControllerDelivery,
		GuardAutomaticDelivery: guarded,
		SearchIntake:           search,
	})
	if err != nil {
		return SendResult{}, err
	}
	defer response.Body.Close()
	if search && unsupportedSearchSend(response) {
		return SendResult{}, controllerDeliveryUnavailableError{unreachable(fmt.Errorf(
			"%w: POST %s returned %d without serving the guarded Search send", ErrUnavailable, route, response.StatusCode))}
	}
	switch {
	case response.StatusCode == http.StatusAccepted:
		return keptSend(response)
	case response.StatusCode == http.StatusUnauthorized:
		return SendResult{}, fmt.Errorf("%w: POST %s (%s): the listener refused Dispatch's identity token (ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE) on two tries, and every send is made on that identity alone; the listener verifies it with its ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE or ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS and takes the source dispatch and the role mark from ENVOY_DISPATCH_PRINCIPAL alone: %w",
			ErrUnavailable, route, input.described(), listenerResponseError(response))
	case response.StatusCode != http.StatusOK:
		err := listenerResponseError(response)
		if response.StatusCode == http.StatusNotFound && !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrRoleNotKept) {
			return SendResult{}, noSessionError{text: err.Error()}
		}
		return SendResult{}, err
	}
	var answer listenerwire.SendResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return SendResult{}, fmt.Errorf("%w: decode POST %s response: %v", ErrUnavailable, route, err)
	}
	return SendResult{
		EnvelopeID: answer.EventID, Recipient: answer.Recipient, Duplicate: answer.Duplicate,
		State: answer.State,
	}, nil
}

func unsupportedSearchSend(response *http.Response) bool {
	switch response.StatusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return response.Header.Get(searchSendCapabilityHeader) != "1"
	default:
		return response.StatusCode >= 300 && response.StatusCode < 400
	}
}

// RolePublishInput is a targeted Dispatch delivery published to a role's topic through the
// listener (PublishToRole): the same body, frame, key, urgency and expects_reply a send carries
// (SendInput), addressed to the role token rather than to a session, and the post the delivery is
// of (Post: the comment whose mention, or the message, it delivers), which the listener writes
// into the copy it keeps and names back to Dispatch when the copy's hour ends.
// Its optional LimitPassed has SendInput's request-start semantics.
type RolePublishInput struct {
	Role               string
	Post               listenerwire.DispatchPost
	Message            string
	Payload            json.RawMessage
	IdempotencyKey     string
	Urgency            string
	ExpectsReply       contracts.ExpectsReply
	ControllerDelivery string
	LimitPassed        func() bool
}

func (input RolePublishInput) described() string {
	return fmt.Sprintf("a publish for role %s, delivering %s %s", input.Role, input.Post.Kind, input.Post.ID)
}

// RolePublishResult is what the listener did with a role publish it took. Kept false is its 200:
// the message reached a session, and EnvelopeID names the envelope forwarded to it, or the
// hand-off's. Session is the session that 200 names: the role's live holder that took the message
// (listenerwire.PublishResponse.Holder), or the role's stopped Legion agent
// whose daemon the listener handed the message to while no live session held the role
// (listenerwire.PublishResponse.Recipient). An answer that names neither, as an older listener's
// may, leaves Session empty. Kept true is its 202: no live session holds the role, and the
// listener keeps the message on the role's kept lane for the next session that holds the role
// live, until KeptUntil (milliseconds since the epoch, zero when the listener named no end);
// EnvelopeID names the kept copy, which for a repeat of an idempotency key whose copy is still
// kept is that earlier copy, and Session is empty, whatever holder the answer names: that holder
// is not live, and the copy goes to whichever session holds the role live next. The result
// carries no duplicate verdict: the route answers one for a repeat, and EnvelopeID names the copy
// the listener holds either way, since this client reads the key-taken answer (post).
type RolePublishResult struct {
	EnvelopeID string
	Kept       bool
	KeptUntil  int64
	Session    string
}

// PublishToRole publishes a Dispatch frame on a role's topic (contracts.RoleTopic)
// through the listener's publish route (cmd/listener/api.go publishHandler), asking it to keep the
// message for the role's next holder when no live session holds the role (keep true, the route's
// own default written out), and naming the post the publish delivers
// (listenerwire.PublishRequest.DispatchPost). The route answers a role publish one of three ways
// (roleSend): 200, a live holder took it or the role's Legion daemon was handed it for the role's
// stopped agent (RolePublishResult.Session); 202, it was kept (RolePublishResult.Kept);
// 404, nothing was kept, which is an error carrying the listener's own text that matches
// ErrNoRoleHolder. Every other answer and every failure is Send's: a refusal the listener named is
// its reason alone; a listener outage (listenerwire.Outage: a 408, a 429, each 5xx but 500) and a
// transport failure are ErrUnavailable and ErrUnreachable; and a publish written whose answer
// missed the client's window is ErrReceiptTimeout, since the listener keeps or forwards the
// message before it answers.
//
// The publish names no session, and the listener keeps such a publish only for the post it names,
// whose copy's end it tells Dispatch (internal/dispatch/outbox settles the attempt it carried); it
// takes the post, and the source dispatch the publish carries as every send does, from
// Dispatch's own identity alone (Send). So the publish is made on that identity and never on the
// shared token (do, identityAlone): a publish the listener's authentication refused on two tries
// fails here, naming the role and the post, as Send's does. A client that presents no identity
// (neither WithAccountTokenFile nor WithGoogleIdentity) refuses it before any listener call
// (ErrNoListenerIdentity, logged at Error). A listener of an earlier release ignores the post and
// answers the publish its 404, which keeps nothing: the attempt fails with the listener's text.
//
// A publish that the listener refuses for its size goes out once more with the frame's stand-in, as
// Send's does.
func (c *Client) PublishToRole(ctx context.Context, input RolePublishInput) (RolePublishResult, error) {
	published, err := c.publishToRole(ctx, input)
	if !errors.Is(err, ErrTooLarge) {
		return published, err
	}
	c.warnStandIn(input.described(), input.IdempotencyKey, err)
	input.Payload = standInPayload(input.Payload)
	return c.publishToRole(ctx, input)
}

func standInPayload(frame json.RawMessage) json.RawMessage {
	return json.RawMessage(model.StandInFrame(string(frame)))
}

func (c *Client) warnStandIn(send, key string, refusal error) {
	c.logger.Warn("dispatch: the listener refused a message for its size, so it goes out again with the payload left out",
		"send", send, "idempotency_key", key, "error", refusal.Error())
}

func (c *Client) publishToRole(ctx context.Context, input RolePublishInput) (RolePublishResult, error) {
	payload := string(input.Payload)
	body, err := deliveryBody(sendSource, input.Message, &payload, input.IdempotencyKey, input.Urgency, input.ExpectsReply)
	if err != nil {
		return RolePublishResult{}, fmt.Errorf("encode POST %s body: %w", publishRoute, err)
	}
	if !c.presentsIdentity() {
		err := fmt.Errorf("%w (%s)", ErrNoListenerIdentity, input.described())
		c.logger.Error("dispatch: a publish for a role is refused: this Dispatch presents no identity to the Envoy listener",
			"role", input.Role, "post_kind", input.Post.Kind, "post_id", input.Post.ID, "error", err.Error())
		return RolePublishResult{}, err
	}
	if !contracts.IsDispatchDeliveryClass(input.ControllerDelivery) {
		return RolePublishResult{}, fmt.Errorf("Dispatch %s has invalid controller_delivery %q", input.described(), input.ControllerDelivery)
	}
	if input.ControllerDelivery == contracts.ControllerDeliveryRoutine {
		body.Handoff = new(false)
	}
	keep := true
	post := input.Post
	response, err := c.post(ctx, publishRoute, input.LimitPassed, listenerwire.PublishRequest{
		MessageBody:        body,
		Topic:              contracts.RoleTopic(input.Role),
		Keep:               &keep,
		DispatchPost:       &post,
		ControllerDelivery: input.ControllerDelivery,
	})
	if err != nil {
		return RolePublishResult{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return RolePublishResult{}, fmt.Errorf("%w: POST %s (%s): the listener refused Dispatch's identity token (ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE) on two tries, and a role publish is made on that identity alone; the listener verifies it with its ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE or ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS and takes the source dispatch and the post it delivers from ENVOY_DISPATCH_PRINCIPAL alone: %w",
			ErrUnavailable, publishRoute, input.described(), listenerResponseError(response))
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusAccepted {
		err := listenerResponseError(response)
		if response.StatusCode == http.StatusNotFound && !errors.Is(err, ErrUnavailable) {
			return RolePublishResult{}, roleRefusalError{kind: ErrNoRoleHolder, reason: err.Error()}
		}
		return RolePublishResult{}, err
	}
	var answer listenerwire.PublishResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return RolePublishResult{}, fmt.Errorf("%w: decode POST %s response: %v", ErrUnavailable, publishRoute, err)
	}
	result := RolePublishResult{EnvelopeID: answer.EventID, KeptUntil: answer.KeptUntil}
	switch {
	case response.StatusCode == http.StatusAccepted:
		result.Kept = true
	default:
		result.Session = cmp.Or(answer.Recipient, answer.Holder)
	}
	return result, nil
}

func (c *Client) post(ctx context.Context, route string, limitPassed func() bool, body any) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w: encode POST %s body: %v", ErrUnavailable, route, err)
	}
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { written.Store(info.Err == nil) },
	})
	return c.do(ctx, "POST "+route, true, limitPassed, func() (*http.Request, error) {
		written.Store(false)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+route, bytes.NewReader(encoded))
		if err != nil {
			return nil, fmt.Errorf("%w: build POST %s request: %v", ErrUnavailable, route, redact.Cause(err, c.baseURL))
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
		return request, nil
	}, func(err error) error { return sendTransportError(route, err, written.Load()) })
}

func (input SendInput) described() string {
	if input.Role == "" {
		return "a send to " + input.TargetSession
	}
	return "a send for role " + input.Role + " to " + input.TargetSession
}

func keptSend(response *http.Response) (SendResult, error) {
	var answer listenerwire.KeptSendResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return SendResult{}, fmt.Errorf("%w: decode POST /v1/messages/send response: %v", ErrUnavailable, err)
	}
	if !answer.Kept {
		return SendResult{}, fmt.Errorf("%w: POST /v1/messages/send answered 202 naming no kept copy", ErrUnavailable)
	}
	return SendResult{EnvelopeID: answer.EventID, Recipient: answer.Recipient, Kept: true}, nil
}

func sendTransportError(route string, err error, requestWritten bool) error {
	timedOut := nettimeout.InChain(err)
	if requestWritten && timedOut {
		return unreachable(fmt.Errorf("%w: %w: POST %s: %w", ErrUnavailable, ErrReceiptTimeout, route, err))
	}
	return unreachable(fmt.Errorf("%w: POST %s: %w", ErrUnavailable, route, err))
}

func listenerResponseError(response *http.Response) error {
	var body listenerwire.APIError
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return listenerRefusal(response, "")
	}
	if response.StatusCode == http.StatusServiceUnavailable && body.Code == listenerwire.CodeMaybeStored {
		return unreachable(fmt.Errorf("%w: %w: listener returned %d: %s", ErrUnavailable, ErrStoreUnconfirmed, response.StatusCode, body.Error))
	}
	if response.StatusCode == http.StatusNotFound && body.Code == listenerwire.CodeRoleNotKept && body.Error != "" {
		return roleRefusalError{kind: ErrRoleNotKept, reason: body.Error}
	}
	if response.StatusCode == http.StatusConflict && body.Code == listenerwire.CodeSearchIntakeController {
		return ErrSearchIntakeController
	}
	if response.StatusCode == http.StatusServiceUnavailable && body.Code == listenerwire.CodeControllerDeliveryUnavailable {
		return controllerDeliveryUnavailableError{listenerRefusal(response, body.Error)}
	}
	return listenerRefusal(response, body.Error)
}

// ErrStoreUnconfirmed reports a send, or a role publish (PublishToRole), the listener answered 503
// with the code that says the message may be stored (listenerwire.CodeMaybeStored): it published
// the envelope and the message bus never acknowledged the publish, so the session may already hold
// it, as after ErrReceiptTimeout. It is a failure of its own rather than ErrReceiptTimeout because
// the listener did answer; it is ErrUnavailable and ErrUnreachable too, as every 503 is.
var ErrStoreUnconfirmed = errors.New("envoy listener could not confirm the send was stored")

// ErrSearchIntakeController means the broker guard refused a Search intake send before storage.
var ErrSearchIntakeController = errors.New("the recipient holds or is taking a controller role")

// ErrControllerDeliveryUnavailable reports that the listener refused an automatic send before publication.
var ErrControllerDeliveryUnavailable = errors.New("controller delivery authority is unavailable")

type controllerDeliveryUnavailableError struct{ error }

func (controllerDeliveryUnavailableError) Is(target error) bool {
	return target == ErrControllerDeliveryUnavailable
}

func (e controllerDeliveryUnavailableError) Unwrap() error { return e.error }

func listenerRefusal(response *http.Response, reason string) error {
	code := response.StatusCode
	if code == http.StatusRequestEntityTooLarge {
		return tooLargeError{text: cmp.Or(reason, fmt.Sprintf("listener returned %d", code))}
	}
	if reason != "" {
		if listenerwire.Outage(code) {
			return unreachable(fmt.Errorf("%w: listener returned %d: %s", ErrUnavailable, code, reason))
		}
		return errors.New(reason)
	}
	return unavailableStatus(code, fmt.Errorf("%w: listener returned %d", ErrUnavailable, code))
}

func listFailure(response *http.Response, route string) error {
	var body listenerwire.APIError
	decoded := json.NewDecoder(response.Body).Decode(&body) == nil
	if decoded && response.StatusCode == http.StatusServiceUnavailable && body.Code == listenerRefillingCode {
		return &RefillingError{RetryAfter: response.Header.Get("Retry-After"), route: route, reason: body.Error}
	}
	if !decoded || body.Error == "" {
		return unavailableStatus(response.StatusCode,
			fmt.Errorf("%w: %s returned %d", ErrUnavailable, route, response.StatusCode))
	}
	return unavailableStatus(response.StatusCode,
		fmt.Errorf("%w: %s returned %d: %s", ErrUnavailable, route, response.StatusCode, body.Error))
}
