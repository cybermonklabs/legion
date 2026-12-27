package nativeclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/publish"
)

// A session's own sends (Send) go into ENVOY_NOTIFICATIONS on the connection of the context the
// session moved to last, through package publish (publish.SessionSender), so a session's send names
// each acknowledgement as the daemon's publish does.
//
// The caller draws one publication id of 128 random bits for the logical send (NewPublicationID)
// and passes it to every retry of it. The id is the publish's Nats-Msg-Id, so the stream's
// duplicate window keeps one copy however often the send goes again, and a duplicate answer is the
// send's own earlier publish, since no other session can learn the id before that publish stores
// it.
//
// An agent's send, whose envelope source is agent, is the one the sender budget counts: each call
// takes one charge through the catch-up service before it publishes. The charge names no
// publication and the service deduplicates none, so a retry takes a charge of its own, and nothing
// gives one back, whatever the stream answers. So every refusal this process can make itself comes
// before the charge. The session does not know whether the operator set a rate, so a charge that
// gets no answer stops the send where none is set too.
//
// An envelope that validates goes whether or not it carries a payload or a payload_ref: a one-line
// message lives wholly in its payload_summary, and the listener builds every such message with no
// payload.

// ErrEnding is the error of a Send, a Suspend, a Follow, an Unfollow or a HoldRole on a session
// that is ending, and of each Follow or Unfollow pending when the end begins.
var ErrEnding = errors.New("nativeclient: the session is ending")

// Sent is what Send did with a send: the stream's answer, and the send's charge.
type Sent struct {
	// Stored is the stream's answer: ResultStored with the sequence this publish stored, or
	// ResultDuplicate with that of the copy an earlier attempt of the same send stored.
	publish.Stored
	// Counted says this call took one message from the sender's budget, which stays taken whatever
	// the stream answered.
	Counted bool
}

// Unavailable is a send that published nothing because asking again can clear what stopped it: its
// charge got no answer, or an unavailable one, or the session had no connection. The same send,
// under the same publication id, may go again after RetryAfter, and takes a new charge.
type Unavailable struct {
	RetryAfter time.Duration
	// Reason is the cause the catch-up service named with its unavailable answer to the charge, and
	// empty where it named none or none came: sender_rate_limited for a sender whose budget is
	// empty, whose RetryAfter is the wait until the budget holds one message again.
	Reason listenerwire.CatchupRefusalReason
	Err    error
}

func (e *Unavailable) Error() string {
	return fmt.Sprintf("nativeclient: the send published nothing; send it again after %s: %v", e.RetryAfter, e.Err)
}

func (e *Unavailable) Unwrap() error { return e.Err }

// ChargeRefused is a send whose charge the catch-up service refused with a code other than
// unavailable, Refusal as it answered it, its retry included where the code carries one: nothing
// was published.
type ChargeRefused struct {
	Refusal listenerwire.CatchupRefusal
}

func (e *ChargeRefused) Error() string {
	return fmt.Sprintf("nativeclient: the catch-up service refused the send's charge: %s", e.Refusal.Code)
}

// NewPublicationID draws the publication id of one logical send: 128 bits from the session's
// random source (SessionConfig.Random) as 32 lowercase hexadecimal characters, a message id
// (native.MsgIDPublicationID), by which the stream's duplicate window knows the send. The caller
// passes the same id to every retry of the send. Draws on several goroutines read the source one at
// a time.
func (s *Session) NewPublicationID() (native.PublicationID, error) {
	drawn, err := s.drawID()
	if err != nil {
		return native.PublicationID{}, fmt.Errorf("nativeclient: draw a publication id: %w", err)
	}
	return native.MsgIDPublicationID(drawn), nil
}

// newChangeID draws the change id of one context change, the machine's Config.NewChangeID, from
// the same source as each publication id, so a test that sets SessionConfig.Random knows both.
func (s *Session) newChangeID() (string, error) {
	drawn, err := s.drawID()
	if err != nil {
		return "", fmt.Errorf("nativeclient: draw a change id: %w", err)
	}
	return drawn, nil
}

// drawID draws 128 bits from the session's random source as 32 lowercase hexadecimal characters,
// reading the source under randomMu, one draw at a time.
func (s *Session) drawID() (string, error) {
	var drawn [16]byte
	s.randomMu.Lock()
	_, err := io.ReadFull(s.random, drawn[:])
	s.randomMu.Unlock()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(drawn[:]), nil
}

// Send publishes env to subject, a send of the session's own, under publication id id, one
// NewPublicationID drew for this logical send, on the connection of the context the session moved
// to last. An agent's send takes one charge of the sender's budget first; a send of another source
// takes none. It answers the stream's acknowledgement and whether the send was counted (Sent), or
// why nothing was stored: a *publish.Refused or *publish.Outage as package publish names each
// answer of the stream; a *publish.Refused before the charge for an id that is not one
// NewPublicationID draws (ReasonPublicationID), a subject outside notifications., longer than
// native.SubjectMaxBytes or with an empty, wildcard or invalid token (ReasonSubject), an envelope
// that does not validate, a blank payload_summary among its failures, or names another topic
// (ReasonEnvelope), or a message past the source admission limit (ReasonTooLarge); an *Unavailable
// or *ChargeRefused for its charge; and
// ErrClosed or ErrEnding for a session that sends no more. A counted send whose publish fails still
// answers its charge in Sent. ctx bounds the charge and the publish.
func (s *Session) Send(ctx context.Context, subject string, id native.PublicationID, env listenerwire.Envelope) (Sent, error) {
	if id.Kind != native.PublicationIDKindMsgID || !randomID(id.Text) {
		return Sent{}, &publish.Refused{Reason: publish.ReasonPublicationID, Subject: subject,
			Err: fmt.Errorf("%q is not a message id of 128 random bits as 32 lowercase hexadecimal characters", id.Text)}
	}
	if !notificationSubject(subject) {
		return Sent{}, &publish.Refused{Reason: publish.ReasonSubject, Subject: subject, Err: nats.ErrBadSubject}
	}
	body, err := publish.EnvelopeBody(subject, env)
	if err != nil {
		return Sent{}, &publish.Refused{Reason: publish.ReasonEnvelope, Subject: subject, Err: err}
	}
	on, err := s.sendLink(ctx)
	if err != nil {
		return Sent{}, err
	}
	limit := on.link.MaxPayload()
	if s.sourceLimit != 0 {
		limit = min(limit, s.sourceLimit)
	}
	if size := int64(bus.MessageBytes(bus.NotificationMessage(subject, id.Text, body))); size > limit {
		return Sent{}, &publish.Refused{Reason: publish.ReasonTooLarge, Subject: subject,
			Err: fmt.Errorf("the message is %d bytes with its headers, past the source admission limit of %d", size, limit)}
	}
	var sent Sent
	if env.Source == agentSource {
		if sent.Counted, err = s.charge(ctx, on, env.Source); err != nil {
			return Sent{}, err
		}
	}
	sent.Stored, err = on.link.Store(ctx, subject, id.Text, body)
	return sent, err
}

func notificationSubject(subject string) bool {
	if len(subject) > native.SubjectMaxBytes || !strings.HasPrefix(subject, "notifications.") {
		return false
	}
	for token := range strings.SplitSeq(subject, ".") {
		if !native.ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

// agentSource is the one envelope source the sender budget counts.
const agentSource = "agent"

// sendOn is the connection a send goes out on: the link of context cid.
type sendOn struct {
	cid  string
	link link
}

// sendLink is the connection of the context the session moved to last, which carries the
// session's sends, or why there is none to send on.
func (s *Session) sendLink(ctx context.Context) (sendOn, error) {
	type taken struct {
		on  sendOn
		err error
	}
	t, err := onLoop(s, ctx, func() taken {
		if s.ending {
			return taken{err: ErrEnding}
		}
		c := s.contexts[s.current]
		return taken{on: sendOn{cid: c.id, link: c.link}}
	})
	switch {
	case err != nil:
		return sendOn{}, err
	case t.err == nil && t.on.link == nil:
		return sendOn{}, &Unavailable{RetryAfter: DefaultRetry, Err: errNotConnected}
	}
	return t.on, t.err
}

// charge takes one charge of the session's sender budget for a message of envelope source source,
// on on's connection, and reports whether the service counted it.
func (s *Session) charge(ctx context.Context, on sendOn, source string) (counted bool, err error) {
	answer, err := s.requestCharge(ctx, on, source)
	if err != nil {
		return false, &Unavailable{RetryAfter: DefaultRetry, Err: err}
	}
	ref := answer.Refusal
	switch {
	case ref == nil:
		return answer.Result.Counted, nil
	case ref.Code != listenerwire.CatchupRefusalUnavailable:
		return false, &ChargeRefused{Refusal: *ref}
	}
	cause := errors.New("the catch-up service answered the charge unavailable")
	if ref.Reason != "" {
		cause = fmt.Errorf("%w: %s", cause, ref.Reason)
	}
	return false, &Unavailable{RetryAfter: retryWait(*ref.RetryAfterMs), Reason: ref.Reason, Err: cause}
}

// requestCharge sends the charge and returns its answer, within ctx and StoreAnswer. An answer that
// does not decode, or that names another request, is counted and taken as none.
func (s *Session) requestCharge(ctx context.Context, on sendOn, source string) (listenerwire.CatchupChargeAnswer, error) {
	const verb = listenerwire.CatchupVerbCharge
	var none listenerwire.CatchupChargeAnswer
	subject, err := native.SessionServiceSubject(string(verb), s.sid, on.cid)
	if err != nil {
		return none, fmt.Errorf("nativeclient: %w", err)
	}
	request := listenerwire.CatchupChargeRequest{RequestID: id.New(), Source: source}
	data, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		return none, fmt.Errorf("nativeclient: %w", err)
	}
	rctx, cancel := clock.WithShownTimeout(s.clock, ctx, s.storeAnswer)
	defer cancel()
	msg, err := on.link.Request(rctx, subject, data)
	if err != nil {
		if errors.Is(err, nats.ErrNoResponders) {
			s.postCount(on.cid, CountNoResponders, string(verb))
		}
		return none, fmt.Errorf("the charge got no answer: %w", err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupChargeAnswer](msg.Data)
	if err == nil && answer.RequestID != request.RequestID {
		err = fmt.Errorf("the answer names request %q, not %q", answer.RequestID, request.RequestID)
	}
	if err != nil {
		s.postCount(on.cid, CountReplyRefused, fmt.Sprintf("%s: %v", verb, err))
		return none, fmt.Errorf("the charge got no answer it takes: %w", err)
	}
	return answer, nil
}

// randomID reports whether text is 128 random bits as 32 lowercase hexadecimal characters, the
// form NewPublicationID draws.
func randomID(text string) bool {
	if len(text) != 32 {
		return false
	}
	for i := range len(text) {
		if c := text[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// postCount makes a count of the session's on its loop, which every count is made on.
func (s *Session) postCount(cid, reason, detail string) {
	s.post(func() { s.count(cid, reason, detail) })
}
