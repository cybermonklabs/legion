package envoy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

// SendStateConnected and SendStateStopped are two of the three values a send's answer puts in
// `state` (cmd/listener, sendHandler), beside the recipient_state the registry's age gives.
// Connected means the relay subscriber of a session whose entry stands answered the listener's
// probe or kept silent, or that a plugin of a session the listener knows only by its record
// answered it, which the answer names unresponsive; stopped means the listener knows the session
// only by its record and the probe met silence or no responders, so the message is stored for
// the session's own consumer and reaches it when it runs again. A session whose entry stands and
// whose probe met no responders gets no state at all, beside recipient_state unresponsive. The
// third, no_receiver, means the probe passed but the session advertises no delivery mode, as a
// Claude Code terminal does while no mod is connected to it; that answer names no
// recipient_state. Only a send whose payload names no delivery mode can get it, and Dispatch
// reads it, and no state, as it reads connected: only stopped is queued.
const (
	SendStateConnected = listenerwire.SendConnected
	SendStateStopped   = listenerwire.SendStopped
)

// SendInput is a targeted Dispatch delivery through the listener. Project is the event's project,
// empty for no project; the client's SessionCopyForm chooses whether the send names it.
// LimitPassed, when non-nil, is asked after identity acquisition before each request starts;
// the caller judges the limit on its own clock, without cancelling a request already started.
// EarlierRelease sends as a release before the controller delivery classes did: on the send route
// with no class, so ControllerDelivery must be empty. A listener of an earlier release serves that
// route to every session; a listener of this release refuses a classless Dispatch send with a 503
// (cmd/listener's refuseClasslessDispatch), which is ErrUnreachable. Only the side question carrier
// that runs after a way back to an earlier release sets it (graphkit.Server.CarryOwedSideQuestions).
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
	EarlierRelease         bool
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
// target, and so does a send to a session whose entry stands and whose probe met no responders,
// which the listener names unresponsive and never stopped. A send for a role that the listener
// kept on the role's kept lane, because the role's claim named another session than the target
// when the send arrived, answers no State, and EnvelopeID names the copy the lane holds: the
// message reaches the session that holds the role, live, through the lane's walk, and the
// delivery records it sent like any other.
type SendResult struct {
	EnvelopeID string
	Recipient  string
	Duplicate  bool
	State      string
	Kept       bool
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
	sendRoute                       = "/v1/messages/send"
	searchSendRoute                 = "/v1/messages/send/search-v1"
	routineSendRoute                = "/v1/messages/send/routine-v1"
	publishRoute                    = "/v1/messages/publish"
	routinePublishRoute             = "/v1/messages/publish/routine-v1"
	searchSendCapabilityHeader      = "Envoy-Search-Send"
	routineDeliveryCapabilityHeader = "Envoy-Routine-Delivery"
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
// consumer (SendResult). A send that set ConnectedOnly and met a session that is not connected
// now is refused instead, 409 with the listener's reason "the session is stopped", which arrives
// here as that reason alone (listenerResponseError). Every 404 whose body names the listener's
// reason, but a marked send's that kept nothing (below), is an error carrying that text that
// matches ErrNotFound (noSessionError): for a send with no role mark, the listener holds no live
// session under the target, knows no record of it and handed the message to no daemon. A send for
// a role (SendInput.Role) gets that 404 for the same reason and in the same words: the route
// reads the
// role's claim first, and goes on to the target, and to its 404, only when the claim names the
// target; a claim naming another session, or none, is the route's 200 for a send it handed to the
// role's daemon, its 202 for one it kept, or, where no session holds the role live, no daemon
// took the send and the send names no source session, its 404 with the code role_not_kept
// (listenerwire.CodeRoleNotKept), which is ErrRoleNotKept and never ErrNotFound. A 404 whose body
// names no reason is ErrUnavailable, and no other refusal matches ErrNotFound. A send for a role
// that nobody holds and no session can claim is its 400, which fails the send for good. A send for a
// role that the listener kept for the role's next holder is its 202, which names the kept copy
// (keptSend).
//
// Every send carries the source dispatch (sendSource), and a send for a role its role mark, which
// the listener takes from Dispatch's own identity alone, so every send is made on that identity
// and never on the shared token (listenerCall, identityAlone): a send the listener's authentication
// refused on two tries fails here, naming the send, and the delivery records it. A client that
// presents no identity (neither WithAccountTokenFile nor WithGoogleIdentity) refuses every send
// before any listener call (ErrNoListenerIdentity, logged at Error): the listener refuses the
// source dispatch from every other credential, and a send for a role made unmarked would not reach
// the session that takes the role from the target.
//
// A routine send (contracts.ControllerDeliveryRoutine) goes to the listener's routine route
// (routineSendRoute) alone, never to the send route, which a listener of an earlier release serves
// without the delivery guard. It is ErrControllerDeliveryUnavailable, and ErrUnreachable, when
// no listener that serves that route answered it: an answer without the route's capability header
// that says the route is missing or that a gateway stood in for the listener
// (unsupportedRoutineDelivery), or a transport failure (sendTransportError).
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
	if input.EarlierRelease != (input.ControllerDelivery == "") || (!input.EarlierRelease && !contracts.IsDispatchDeliveryClass(input.ControllerDelivery)) {
		return SendResult{}, fmt.Errorf("Dispatch send to %s with key %q has invalid controller_delivery %q",
			input.TargetSession, input.IdempotencyKey, input.ControllerDelivery)
	}
	search := input.ControllerDelivery == contracts.ControllerDeliverySearch
	routine := input.ControllerDelivery == contracts.ControllerDeliveryRoutine
	automatic := search || routine
	if automatic {
		body.Handoff = new(false)
	}
	guarded := automatic && input.GuardAutomaticDelivery
	route := sendRoute
	switch {
	case search:
		route = searchSendRoute
	case routine:
		route = routineSendRoute
	}
	var answered json.RawMessage
	status, refusal, err := c.post(ctx, route, input.LimitPassed, listenerwire.SendRequest{
		MessageBody:            body,
		TargetSession:          input.TargetSession,
		ConnectedOnly:          input.ConnectedOnly,
		DirectSend:             input.DirectSend,
		Role:                   input.Role,
		Project:                c.sessionCopyForm.SendProject(input.Project),
		ControllerDelivery:     input.ControllerDelivery,
		GuardAutomaticDelivery: guarded,
		SearchIntake:           search,
	}, &answered)
	if err != nil {
		return SendResult{}, err
	}
	if search && unsupportedSearchSend(refusal) {
		return SendResult{}, controllerDeliveryUnavailableError{unreachable(fmt.Errorf(
			"%w: POST %s returned %d without serving the guarded Search send", ErrUnavailable, route, refusal.Status))}
	}
	if routine && unsupportedRoutineDelivery(refusal) {
		return SendResult{}, unservedRoutineDelivery(route, refusal)
	}
	if refusal != nil {
		err := listenerResponseError(refusal)
		switch {
		case refusal.Status == http.StatusUnauthorized:
			return SendResult{}, fmt.Errorf("%w: POST %s (%s): the listener refused Dispatch's identity token (ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE) on two tries, and every send is made on that identity alone; the listener verifies it with its ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE or ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS and takes the source dispatch and the role mark from ENVOY_DISPATCH_PRINCIPAL alone: %w",
				ErrUnavailable, route, input.described(), err)
		case refusal.Status == http.StatusNotFound && !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrRoleNotKept):
			var answer listenerwire.NoLiveSessionRefusal
			gone := json.Unmarshal(refusal.Body, &answer) == nil && answer.State == listenerwire.SessionGone
			return SendResult{}, noSessionError{text: err.Error(), gone: gone}
		}
		return SendResult{}, err
	}
	if status == http.StatusAccepted {
		return keptSend(answered)
	}
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(answered, &answer); err != nil {
		return SendResult{}, fmt.Errorf("%w: decode POST %s response: %v", ErrUnavailable, route, err)
	}
	return SendResult{
		EnvelopeID: answer.EventID, Recipient: answer.Recipient, Duplicate: answer.Duplicate,
		State: answer.State,
	}, nil
}

func unsupportedSearchSend(refusal *listenerclient.Refusal) bool {
	if refusal == nil {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return refusal.Header.Get(searchSendCapabilityHeader) != "1"
	default:
		return refusal.Status >= 300 && refusal.Status < 400
	}
}

func unsupportedRoutineDelivery(refusal *listenerclient.Refusal) bool {
	if refusal == nil {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return refusal.Header.Get(routineDeliveryCapabilityHeader) != "1"
	default:
		return refusal.Status >= 300 && refusal.Status < 400
	}
}

func unservedRoutineDelivery(route string, refusal *listenerclient.Refusal) error {
	return controllerDeliveryUnavailableError{unreachable(fmt.Errorf(
		"%w: POST %s returned %d without serving the routine route", ErrUnavailable, route, refusal.Status))}
}

func routineDeliveryRoute(path string) bool {
	return strings.HasSuffix(path, routineSendRoute) || strings.HasSuffix(path, routinePublishRoute)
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

// PublishToRole publishes a Dispatch frame on a role's topic (subjectnames.RoleTopic)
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
// shared token (listenerCall, identityAlone): a publish the listener's authentication refused on
// two tries fails here, naming the role and the post, as Send's does. A client that presents no
// identity (neither WithAccountTokenFile nor WithGoogleIdentity) refuses it before any listener
// call (ErrNoListenerIdentity, logged at Error). A listener of an earlier release ignores the post
// and answers the publish its 404, which keeps nothing: the attempt fails with the listener's text.
//
// A routine publish (contracts.ControllerDeliveryRoutine) goes to the routine publish route
// (routinePublishRoute) alone, and fails as a routine send does (Send) when no listener that
// serves that route answered it, before any 404 is read as ErrNoRoleHolder.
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
	routine := input.ControllerDelivery == contracts.ControllerDeliveryRoutine
	if routine {
		body.Handoff = new(false)
	}
	route := publishRoute
	if routine {
		route = routinePublishRoute
	}
	keep := true
	post := input.Post
	var answer listenerwire.PublishResponse
	status, refusal, err := c.post(ctx, route, input.LimitPassed, listenerwire.PublishRequest{
		MessageBody:        body,
		Topic:              subjectnames.RoleTopic(input.Role),
		Keep:               &keep,
		DispatchPost:       &post,
		ControllerDelivery: input.ControllerDelivery,
	}, &answer)
	if err != nil {
		return RolePublishResult{}, err
	}
	if routine && unsupportedRoutineDelivery(refusal) {
		return RolePublishResult{}, unservedRoutineDelivery(route, refusal)
	}
	if refusal != nil {
		err := listenerResponseError(refusal)
		switch {
		case refusal.Status == http.StatusUnauthorized:
			return RolePublishResult{}, fmt.Errorf("%w: POST %s (%s): the listener refused Dispatch's identity token (ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE) on two tries, and a role publish is made on that identity alone; the listener verifies it with its ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE or ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS and takes the source dispatch and the post it delivers from ENVOY_DISPATCH_PRINCIPAL alone: %w",
				ErrUnavailable, route, input.described(), err)
		case refusal.Status == http.StatusNotFound && !errors.Is(err, ErrUnavailable):
			return RolePublishResult{}, roleRefusalError{kind: ErrNoRoleHolder, reason: err.Error()}
		}
		return RolePublishResult{}, err
	}
	result := RolePublishResult{EnvelopeID: answer.EventID, KeptUntil: answer.KeptUntil}
	switch {
	case status == http.StatusAccepted:
		result.Kept = true
	default:
		result.Session = cmp.Or(answer.Recipient, answer.Holder)
	}
	return result, nil
}

func (c *Client) post(ctx context.Context, path string, limitPassed func() bool, body, answer any) (int, *listenerclient.Refusal, error) {
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { written.Store(info.Err == nil) },
	})
	call := c.newCall(http.MethodPost, path)
	call.identityAlone, call.limitPassed = true, limitPassed
	call.prepare = func(request *http.Request) {
		written.Store(false)
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	}
	call.transport = func(err error) error {
		failure := sendTransportError(path, err, written.Load())
		if routineDeliveryRoute(path) {
			return controllerDeliveryUnavailableError{failure}
		}
		return failure
	}
	status, refusal, err := call.ask(ctx, "", body, answer)
	if err == nil && refusal == nil && status != http.StatusOK && status != http.StatusAccepted {
		err = fmt.Errorf("%w: listener returned %d", ErrUnavailable, status)
	}
	return status, refusal, err
}

func (input SendInput) described() string {
	if input.Role == "" {
		return "a send to " + input.TargetSession
	}
	return "a send for role " + input.Role + " to " + input.TargetSession
}

func keptSend(body json.RawMessage) (SendResult, error) {
	var answer listenerwire.KeptSendResponse
	if err := json.Unmarshal(body, &answer); err != nil {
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
