package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// SendInput is a targeted Dispatch delivery through Envoy. Project is the event's project,
// empty for no project; the client's SessionCopyForm chooses whether the send names it. Private says that
// Project was private when the message was sent, and a Direct then has Envoy refuse a session outside it.
// LimitPassed, when non-nil, is asked after identity acquisition before each request starts;
// the caller judges the limit on its own clock, without cancelling a request already started.
type SendInput struct {
	TargetSession  string
	Message        string
	Payload        json.RawMessage
	IdempotencyKey string
	Urgency        string
	ExpectsReply   contracts.ExpectsReply
	ConnectedOnly  bool
	DirectSend     *listenerwire.DirectSend
	Project        string
	Private        bool
	LimitPassed    func() bool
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
// which the listener names unresponsive and never stopped.
type SendResult struct {
	EnvelopeID string
	Recipient  string
	Duplicate  bool
	State      string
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

const sendRoute = "/v1/messages/send"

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
// reason is an error carrying that text that matches ErrNotFound (noSessionError): the listener
// holds no live session under the target, knows no record of it and handed the message to no
// daemon. A 404 whose body names no reason is ErrUnavailable, and no other refusal matches
// ErrNotFound.
//
// Every send carries the source dispatch (sendSource), which the listener takes from Dispatch's own
// identity alone, so every send is made on that identity and never on the shared token
// (listenerCall, identityAlone): a send the listener's authentication refused on two tries fails
// here, naming the send, and the delivery records it. A client that presents no identity (neither
// WithAccountTokenFile nor WithGoogleIdentity) refuses every send before any listener call
// (ErrNoListenerIdentity, logged at Error).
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
			"target_session", input.TargetSession, "error", err.Error())
		return SendResult{}, err
	}
	var answer listenerwire.SendResponse
	refusal, err := c.post(ctx, sendRoute, input.LimitPassed, listenerwire.SendRequest{
		MessageBody:   body,
		TargetSession: input.TargetSession,
		ConnectedOnly: input.ConnectedOnly,
		DirectSend:    input.DirectSend,
		Project:       c.sessionCopyForm.SendProject(input.Project),
	}, &answer)
	if err != nil {
		return SendResult{}, err
	}
	if refusal != nil {
		err := listenerResponseError(refusal)
		switch {
		case refusal.Status == http.StatusUnauthorized:
			return SendResult{}, fmt.Errorf("%w: POST %s (%s): the listener refused Dispatch's identity token (ENVOY_ACCOUNT_TOKEN_FILE or ENVOY_ACCOUNT_GOOGLE_AUDIENCE) on two tries, and every send is made on that identity alone; the listener verifies it with its ENVOY_OIDC_ISSUER/ENVOY_OIDC_AUDIENCE or ENVOY_OIDC_GOOGLE_AUDIENCE/ENVOY_OIDC_GOOGLE_ACCOUNTS and takes the source dispatch from ENVOY_DISPATCH_PRINCIPAL alone: %w",
				ErrUnavailable, sendRoute, input.described(), err)
		case refusal.Status == http.StatusNotFound && !errors.Is(err, ErrUnavailable):
			return SendResult{}, noSessionError{text: err.Error()}
		}
		return SendResult{}, err
	}
	return SendResult{
		EnvelopeID: answer.EventID, Recipient: answer.Recipient, Duplicate: answer.Duplicate,
		State: answer.State,
	}, nil
}

func standInPayload(frame json.RawMessage) json.RawMessage {
	return json.RawMessage(model.StandInFrame(string(frame)))
}

func (c *Client) warnStandIn(send, key string, refusal error) {
	c.logger.Warn("dispatch: the listener refused a message for its size, so it goes out again with the payload left out",
		"send", send, "idempotency_key", key, "error", refusal.Error())
}

func (c *Client) post(ctx context.Context, path string, limitPassed func() bool, body, answer any) (*listenerclient.Refusal, error) {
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
	call.transport = func(err error) error { return sendTransportError(path, err, written.Load()) }
	status, refusal, err := call.ask(ctx, "", body, answer)
	if err == nil && refusal == nil && status != http.StatusOK {
		err = fmt.Errorf("%w: listener returned %d", ErrUnavailable, status)
	}
	return refusal, err
}

func (input SendInput) described() string { return "a send to " + input.TargetSession }

func sendTransportError(route string, err error, requestWritten bool) error {
	timedOut := nettimeout.InChain(err)
	if requestWritten && timedOut {
		return unreachable(fmt.Errorf("%w: %w: POST %s: %w", ErrUnavailable, ErrReceiptTimeout, route, err))
	}
	return unreachable(fmt.Errorf("%w: POST %s: %w", ErrUnavailable, route, err))
}
