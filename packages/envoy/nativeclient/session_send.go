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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/publish"
)

// A session's own sends (Send): each publishes an envelope into ENVOY_NOTIFICATIONS on the
// connection of the context the session moved to last, under a publication id of 128 random bits
// that the caller draws once for the logical send (NewPublicationID) and passes to every retry of
// it. The id is the publish's Nats-Msg-Id, so the stream's duplicate window keeps one copy however
// often the send goes again, and a duplicate answer is the send's own earlier publish, since no
// other session can learn the id before that publish stores it. The publish and every answer of it
// are package publish's (publish.SessionSender), so a session's send names each acknowledgement as
// the daemon's publish does.
//
// An agent's send, whose envelope source is agent, is the one the sender budget counts: before it
// publishes, the session reserves it with the catch-up service under its publication id, so a
// retry reuses a reservation still open. A reservation with no answer within StoreAnswer, or
// answered unavailable, publishes nothing and answers *Unavailable, after which the same send may
// go again; any other refusal is the caller's as the service answered it (*ReservationRefused).
// Once the publish has its answer, a counted reservation is settled by it (settleOutcome). A send
// of another source is not counted, and reserves nothing.
//
// A send that cannot carry a body goes nowhere: an envelope that does not validate or names
// another topic, one that carries no payload, and one past the source admission limit are each
// refused before anything is sent.

// ReasonEmpty is the reason of a send refused before anything was sent because its envelope
// carries no body, no payload and no payload_ref, which would reach each recipient as an empty
// message.
const ReasonEmpty publish.Reason = "empty"

// unavailableRetry is the wait before a send may go again after a reservation that got no answer
// it takes, and after a send the session had no connection for: the catch-up service's own retry
// for an unavailable answer.
const unavailableRetry = time.Duration(listenerwire.CatchupUnavailableRetryAfterMs) * time.Millisecond

// errEnding is why a session that is ending suspends nothing and sends nothing.
var errEnding = errors.New("nativeclient: the session is ending")

// Sent is what Send did with a send: the stream's answer, and the send's reservation.
type Sent struct {
	// Stored is the stream's answer: ResultStored with the sequence this publish stored, or
	// ResultDuplicate with that of the copy an earlier attempt of the same send stored.
	publish.Stored
	// Counted says the send's reservation charged the sender's budget; Settled says the catch-up
	// service answered its settle, and Refunded that the settle gave the charge back.
	Counted, Settled, Refunded bool
}

// Unavailable is a send that published nothing because asking again can clear what stopped it:
// its reservation got no answer, or an unavailable one, or the session had no connection. The same
// send, under the same publication id, may go again after RetryAfter.
type Unavailable struct {
	RetryAfter time.Duration
	Err        error
}

func (e *Unavailable) Error() string {
	return fmt.Sprintf("nativeclient: the send published nothing; send it again after %s: %v", e.RetryAfter, e.Err)
}

func (e *Unavailable) Unwrap() error { return e.Err }

// ReservationRefused is a send whose reservation the catch-up service refused, Refusal as it
// answered it, rate_limited with its retry_after_ms among them: nothing was published.
type ReservationRefused struct {
	Refusal listenerwire.CatchupRefusal
}

func (e *ReservationRefused) Error() string {
	return fmt.Sprintf("nativeclient: the catch-up service refused the send's reservation: %s", e.Refusal.Code)
}

// NewPublicationID draws the publication id of one logical send: 128 bits from the session's
// random source (SessionConfig.Random) as 32 lowercase hexadecimal characters, a message id
// (native.MsgIDPublicationID), by which its reservation and the stream's duplicate window both
// know the send. The caller passes the same id to every retry of the send.
func (s *Session) NewPublicationID() (native.PublicationID, error) {
	var drawn [16]byte
	if _, err := io.ReadFull(s.random, drawn[:]); err != nil {
		return native.PublicationID{}, fmt.Errorf("nativeclient: draw a publication id: %w", err)
	}
	return native.MsgIDPublicationID(hex.EncodeToString(drawn[:])), nil
}

// Send publishes env to subject, a send of the session's own, under publication id id, one
// NewPublicationID drew for this logical send, on the connection of the context the session moved
// to last; the file's doc names each step. It answers the stream's acknowledgement with the
// send's reservation (Sent), or why nothing was stored: a *publish.Refused or *publish.Outage as
// package publish names each answer of the stream, a *publish.Refused before anything was sent
// for an id that is not one NewPublicationID draws (ReasonPublicationID), an envelope that does
// not validate or names another topic (ReasonEnvelope), one with no body (ReasonEmpty) or a body
// past the source admission limit (ReasonTooLarge), an *Unavailable or *ReservationRefused for its
// reservation, and ErrClosed or errEnding for a session that sends no more. A failed publish of a
// counted send still returns its reservation in Sent. ctx bounds the reservation and the publish;
// the settle runs within the session's life and StoreAnswer, so a caller that stops waiting still
// settles what it reserved.
func (s *Session) Send(ctx context.Context, subject string, id native.PublicationID, env listenerwire.Envelope) (Sent, error) {
	if id.Kind != native.PublicationIDKindMsgID || !randomID(id.Text) {
		return Sent{}, &publish.Refused{Reason: publish.ReasonPublicationID, Subject: subject,
			Err: fmt.Errorf("%q is not a message id of 128 random bits as 32 lowercase hexadecimal characters", id.Text)}
	}
	body, err := publish.EnvelopeBody(subject, env)
	if err != nil {
		return Sent{}, &publish.Refused{Reason: publish.ReasonEnvelope, Subject: subject, Err: err}
	}
	if strings.TrimSpace(env.Payload) == "" && strings.TrimSpace(env.PayloadRef) == "" {
		return Sent{}, &publish.Refused{Reason: ReasonEmpty, Subject: subject, Err: errors.New("the envelope carries no payload and no payload_ref")}
	}
	on, err := s.sendLink(ctx)
	if err != nil {
		return Sent{}, err
	}
	limit := s.sourceLimit
	if limit == 0 {
		limit = on.link.MaxPayload()
	}
	if int64(len(body)) > limit {
		return Sent{}, &publish.Refused{Reason: publish.ReasonTooLarge, Subject: subject,
			Err: fmt.Errorf("the body is %d bytes, past the source admission limit of %d", len(body), limit)}
	}
	var sent Sent
	if env.Source == agentSource {
		if sent.Counted, err = s.reserve(ctx, on, id.Text, env.Source); err != nil {
			return Sent{}, err
		}
	}
	sent.Stored, err = on.link.Store(ctx, subject, id.Text, body)
	if sent.Counted {
		sent.Settled, sent.Refunded = s.settle(on, id.Text, settleOutcome(sent.Stored, err))
	}
	return sent, err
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
	got := make(chan taken, 1)
	if !s.post(func() {
		if s.ending {
			got <- taken{err: errEnding}
			return
		}
		c := s.contexts[s.current]
		got <- taken{on: sendOn{cid: c.id, link: c.link}}
	}) {
		return sendOn{}, ErrClosed
	}
	select {
	case t := <-got:
		if t.err == nil && t.on.link == nil {
			t.err = &Unavailable{RetryAfter: unavailableRetry, Err: errNotConnected}
		}
		return t.on, t.err
	case <-s.done:
		return sendOn{}, ErrClosed
	case <-ctx.Done():
		return sendOn{}, ctx.Err()
	}
}

// reserve reserves the send of publicationID, whose envelope source is source, with the catch-up
// service on on's connection, and reports whether the reservation charged the sender's budget.
func (s *Session) reserve(ctx context.Context, on sendOn, publicationID, source string) (bool, error) {
	requestID := newRequestID()
	answer, err := serviceRequest(s, ctx, on, listenerwire.CatchupVerbReserve,
		listenerwire.CatchupReserveRequest{RequestID: requestID, PublicationID: publicationID, Source: source},
		requestID, func(a listenerwire.CatchupReserveAnswer) string { return a.RequestID })
	if err != nil {
		return false, &Unavailable{RetryAfter: unavailableRetry, Err: err}
	}
	switch ref := answer.Refusal; {
	case ref != nil && ref.Code == listenerwire.CatchupRefusalUnavailable:
		// The catch-up decoder takes an unavailable refusal only with its retry_after_ms.
		return false, &Unavailable{RetryAfter: time.Duration(*ref.RetryAfterMs) * time.Millisecond, Err: errors.New("the catch-up service answered the reservation unavailable")}
	case ref != nil:
		return false, &ReservationRefused{Refusal: *ref}
	case answer.Result == nil:
		return false, &Unavailable{RetryAfter: unavailableRetry, Err: errors.New("the reservation's answer holds no result")}
	}
	return answer.Result.Counted, nil
}

// settle settles the reservation of publicationID by outcome on on's connection, and reports
// whether the catch-up service answered it and whether it gave the charge back. A settle that
// fails is counted, and the charge stays spent.
func (s *Session) settle(on sendOn, publicationID string, outcome listenerwire.CatchupSettleOutcome) (settled, refunded bool) {
	requestID := newRequestID()
	answer, err := serviceRequest(s, s.ctx, on, listenerwire.CatchupVerbSettle,
		listenerwire.CatchupSettleRequest{RequestID: requestID, PublicationID: publicationID, Outcome: outcome},
		requestID, func(a listenerwire.CatchupSettleAnswer) string { return a.RequestID })
	switch {
	case err != nil:
		s.postCount(on.cid, CountSettleFailed, fmt.Sprintf("%s: %v", publicationID, err))
		return false, false
	case answer.Result == nil:
		s.postCount(on.cid, CountSettleFailed, fmt.Sprintf("%s: refused %s", publicationID, refusalCode(answer.Refusal)))
		return false, false
	}
	return true, answer.Result.Refunded
}

// settleOutcome is what a settle says of a publish that answered stored and err: stored for a
// copy this publish stored; duplicate for a copy an earlier attempt of the same send stored,
// whose reservation that attempt settled already, so the charge this attempt took goes back;
// not_captured for a subject the stream does not capture; uncertain for a publish that may have
// stored the copy, an acknowledgement that did not come or an earlier attempt still in process;
// and refused for every other failure, each of which stored nothing: a refusal before or at the
// server, a stream's error answer, a publish no copy of the stream took, or a connection that
// could not send.
func settleOutcome(stored publish.Stored, err error) listenerwire.CatchupSettleOutcome {
	var refused *publish.Refused
	var outage *publish.Outage
	switch {
	case err == nil && stored.Result == publish.ResultDuplicate:
		return listenerwire.CatchupSettleDuplicate
	case err == nil:
		return listenerwire.CatchupSettleStored
	case errors.As(err, &refused) && refused.Reason == publish.ReasonUncaptured:
		return listenerwire.CatchupSettleNotCaptured
	case errors.As(err, &refused):
		return listenerwire.CatchupSettleRefused
	case errors.As(err, &outage) && outage.Reason != publish.ReasonNoAcknowledgement && outage.Reason != publish.ReasonInProcess:
		return listenerwire.CatchupSettleRefused
	}
	return listenerwire.CatchupSettleUncertain
}

// serviceRequest sends req, a catch-up request of verb whose request id is requestID, on on's
// connection, and returns its answer, within ctx and StoreAnswer. An answer that does not decode,
// or whose request id (answerID) is another, is counted and taken as none.
func serviceRequest[Req, Ans listenerwire.CatchupWireType](s *Session, ctx context.Context, on sendOn, verb listenerwire.CatchupVerb, req Req, requestID string, answerID func(Ans) string) (Ans, error) {
	var none Ans
	subject, err := native.SessionServiceSubject(string(verb), s.sid, on.cid)
	if err != nil {
		return none, fmt.Errorf("nativeclient: %w", err)
	}
	data, err := listenerwire.EncodeCatchup(req)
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
		return none, fmt.Errorf("the %s request got no answer: %w", verb, err)
	}
	answer, err := listenerwire.DecodeCatchup[Ans](msg.Data)
	if err == nil && answerID(answer) != requestID {
		err = fmt.Errorf("the answer names request %q, not %q", answerID(answer), requestID)
	}
	if err != nil {
		s.postCount(on.cid, CountReplyRefused, fmt.Sprintf("%s: %v", verb, err))
		return none, fmt.Errorf("the %s request got no answer it takes: %w", verb, err)
	}
	return answer, nil
}

// randomID reports whether text is 128 random bits as 32 lowercase hexadecimal characters, the
// form NewPublicationID draws and a reservation keys a send by.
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
