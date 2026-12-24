package envoy

import (
	"bytes"
	"cmp"
	"context"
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
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

var ErrUnavailable = errors.New("envoy listener unavailable")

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

var ErrReceiptTimeout = errors.New("envoy listener did not answer the send in time")

var ErrNotFound = errors.New("envoy listener: session not found")

var ErrNoRoleHolder = errors.New("envoy listener: no live session holds the role")

type roleRefusalError struct {
	kind      error
	reason    string
	answering bool
}

func (e roleRefusalError) Error() string        { return e.reason }
func (e roleRefusalError) Is(target error) bool { return target == e.kind }

func RoleAnswers(err error) bool {
	var refusal roleRefusalError
	return errors.As(err, &refusal) && refusal.kind == ErrNoRoleHolder && refusal.answering
}

type lookupNotFoundError struct{ handoff bool }

func (lookupNotFoundError) Error() string { return ErrNotFound.Error() }

func (lookupNotFoundError) Is(target error) bool { return target == ErrNotFound }

func HandsOff(err error) bool {
	var notFound lookupNotFoundError
	return errors.As(err, &notFound) && notFound.handoff
}

var ErrRoleNotKept = errors.New("envoy listener: a send for a role no session holds live was not kept")

type noSessionError struct{ text string }

func (e noSessionError) Error() string { return e.text }

func (e noSessionError) Is(target error) bool { return target == ErrNotFound }

var ErrRefilling = errors.New("envoy listener: the agent list is refilling")

const listenerRefillingCode = "refilling"

type RefillingError struct {
	RetryAfter string
	route      string
	reason     string
}

func (e *RefillingError) Error() string {
	return fmt.Sprintf("%v: %s returned %d: %s", ErrRefilling, e.route, http.StatusServiceUnavailable, e.reason)
}

func (e *RefillingError) Is(target error) bool { return target == ErrRefilling }

const (
	StateLive         = "live"
	StateUnresponsive = "unresponsive"
	StateGone         = "gone"
	StateStopped      = "stopped"
)

const includeUnresponsive = "?include=" + StateUnresponsive

const includeUnresponsiveAndStopped = includeUnresponsive + "," + StateStopped

const (
	SendStateConnected = "connected"
	SendStateStopped   = "stopped"
)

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

type SendInput struct {
	TargetSession  string
	Message        string
	Payload        json.RawMessage
	IdempotencyKey string
	Urgency        string
	ExpectsReply   contracts.ExpectsReply
	ConnectedOnly  bool
	DirectSend     *listenerwire.DirectSend
	Role           string
}

type SendResult struct {
	EnvelopeID string
	Recipient  string
	Duplicate  bool
	State      string
	Kept       bool
}

type Client struct {
	baseURL      string
	apiToken     string
	identity     listenerIdentity
	httpClient   *http.Client
	window       time.Duration
	clock        clock.Clock
	callDeadline clock.Deadline
	logger       *slog.Logger
}

const CallWindow = 5 * time.Second

var ErrCallWindow = errors.New("envoy listener call window ended")

type callWindowError struct {
	err    error
	window string
}

func (e callWindowError) Error() string {
	return fmt.Sprintf("%v (%v: %s)", e.err, ErrCallWindow, e.window)
}

func (e callWindowError) Unwrap() []error { return []error{e.err, ErrCallWindow} }

func (e callWindowError) Timeout() bool { return true }

func (e callWindowError) Temporary() bool { return true }

func (c *Client) windowEnded(err error, ctx, parent context.Context) error {
	if err == nil || err == io.EOF || ctx.Err() == nil || parent.Err() != nil {
		return err
	}
	window := c.window.String()
	if !c.callDeadline.IsZero() {
		window = "the end " + c.callDeadline.String()
	}
	return callWindowError{err: err, window: window}
}

type Option func(*Client)

func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.window = timeout }
}

func WithClock(clock clock.Clock) Option {
	return func(c *Client) { c.clock = clock }
}

func WithCallDeadline(deadline clock.Deadline) Option {
	return func(c *Client) { c.callDeadline = deadline }
}

func WithToken(token string) Option {
	return func(c *Client) { c.apiToken = token }
}

func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.httpClient = httpClient }
}

func WithAccountTokenFile(path string) Option {
	return func(c *Client) { c.identity = tokenFile(path) }
}

func WithGoogleIdentity(audience string) Option {
	return func(c *Client) { c.identity = &googleIdentity{audience: audience} }
}

func WithLogger(logger *slog.Logger) Option {
	return func(c *Client) { c.logger = logger }
}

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

func (c *Client) do(ctx context.Context, route string, identityAlone bool, build func() (*http.Request, error), transport func(error) error) (*http.Response, error) {
	began := c.clock.Now()
	try := func(shared bool) (*http.Response, error) {
		request, err := build()
		if err != nil {
			return nil, err
		}
		if err := c.authorize(request, shared); err != nil {
			return nil, fmt.Errorf("%s: %w", route, err)
		}
		response, err := c.roundTrip(request)
		if err != nil {
			return nil, transport(c.transportCause(err))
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

func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	const route = "/v1/sessions"
	response, err := c.get(ctx, route, includeUnresponsive)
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
	sessions := make([]Session, len(rows))
	for index, row := range rows {
		sessions[index] = sessionOf(row, row.SessionID)
	}
	return sessions, nil
}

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

func (c *Client) Interest(ctx context.Context, sessionID string) (listenerwire.InterestRow, error) {
	route := "/v1/interests/" + url.PathEscape(sessionID)
	response, err := c.get(ctx, route, "")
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

func (c *Client) Unsubscribe(ctx context.Context, sessionID string, topics []string) ([]string, error) {
	body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: sessionID, Topics: topics})
	if err != nil {
		return nil, fmt.Errorf("encode POST /v1/interests/unsubscribe body: %w", err)
	}
	const route = "POST /v1/interests/unsubscribe"
	response, err := c.do(ctx, route, false, func() (*http.Request, error) {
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

func (c *Client) Session(ctx context.Context, sessionID string) (Session, error) {
	return c.readSession(ctx, sessionID, includeUnresponsive)
}

func (c *Client) SessionIncludingStopped(ctx context.Context, sessionID string) (Session, error) {
	return c.readSession(ctx, sessionID, includeUnresponsiveAndStopped)
}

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
	return c.do(ctx, "GET "+route, false, func() (*http.Request, error) {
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
	sendRoute    = "/v1/messages/send"
	publishRoute = "/v1/messages/publish"
)

const sendSource = "dispatch"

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

func (c *Client) Send(ctx context.Context, input SendInput) (SendResult, error) {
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
	response, err := c.post(ctx, sendRoute, listenerwire.SendRequest{
		MessageBody:   body,
		TargetSession: input.TargetSession,
		ConnectedOnly: input.ConnectedOnly,
		DirectSend:    input.DirectSend,
		Role:          input.Role,
	})
	if err != nil {
		return SendResult{}, err
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusAccepted:
		return keptSend(response)
	case response.StatusCode == http.StatusUnauthorized:
		return SendResult{}, fmt.Errorf("%w: POST %s (%s): the listener refused Dispatch's identity token (ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE) on two tries, and every send is made on that identity alone; the listener verifies it with its ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE or ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS and takes the source dispatch and the role mark from ENVOY_DISPATCH_PRINCIPAL alone: %w",
			ErrUnavailable, sendRoute, input.described(), listenerResponseError(response))
	case response.StatusCode != http.StatusOK:
		err := listenerResponseError(response)
		if response.StatusCode == http.StatusNotFound && !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrRoleNotKept) {
			return SendResult{}, noSessionError{text: err.Error()}
		}
		return SendResult{}, err
	}
	var answer listenerwire.SendResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return SendResult{}, fmt.Errorf("%w: decode POST %s response: %v", ErrUnavailable, sendRoute, err)
	}
	return SendResult{
		EnvelopeID: answer.EventID, Recipient: answer.Recipient, Duplicate: answer.Duplicate,
		State: answer.State,
	}, nil
}

type RolePublishInput struct {
	Role           string
	Post           listenerwire.DispatchPost
	Message        string
	Payload        json.RawMessage
	IdempotencyKey string
	Urgency        string
	ExpectsReply   contracts.ExpectsReply
}

func (input RolePublishInput) described() string {
	return fmt.Sprintf("a publish for role %s, delivering %s %s", input.Role, input.Post.Kind, input.Post.ID)
}

type RolePublishResult struct {
	EnvelopeID string
	Kept       bool
	KeptUntil  int64
	Session    string
}

func (c *Client) PublishToRole(ctx context.Context, input RolePublishInput) (RolePublishResult, error) {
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
	keep := true
	post := input.Post
	response, err := c.post(ctx, publishRoute, listenerwire.PublishRequest{
		MessageBody:  body,
		Topic:        contracts.RoleTopicPrefix + input.Role,
		Keep:         &keep,
		DispatchPost: &post,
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

func (c *Client) post(ctx context.Context, route string, body any) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w: encode POST %s body: %v", ErrUnavailable, route, err)
	}
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { written.Store(info.Err == nil) },
	})
	return c.do(ctx, "POST "+route, true, func() (*http.Request, error) {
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
	return listenerRefusal(response, body.Error)
}

var ErrStoreUnconfirmed = errors.New("envoy listener could not confirm the send was stored")

func listenerRefusal(response *http.Response, reason string) error {
	code := response.StatusCode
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
