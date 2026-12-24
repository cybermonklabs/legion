package nativeclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/id"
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
// go again under the same publication id. The sender's empty budget is one such answer: catch-up
// answers it unavailable with the reason sender_rate_limited and the wait until the budget holds
// one message again, which *Unavailable carries (Reason, RetryAfter), so the send after that wait
// is decided again as the same logical send. Any other refusal is the caller's as the service
// answered it (*ReservationRefused). Once the publish has its answer, a counted reservation is
// settled by it (settleOutcome) under the instance the reservation answered, so the settle reaches
// the one charge this attempt took and never a later reservation of the same publication. A
// duplicate answer settles stored, since the stream holds the message whichever attempt stored it.
// A resend of an attempt whose settle kept the charge and got no answer settles uncertain whatever
// its own answer (uncertainSends). A send of another source is not counted, and reserves nothing.
//
// A send that cannot reach its recipient as a message goes nowhere: an envelope that does not
// validate or names another topic is refused (publish.ReasonEnvelope), and a send with no text for
// its recipient to read is one of them, since the text is the payload where there is one and the
// payload_summary otherwise, and validation refuses a blank payload_summary; a body past the
// source admission limit is refused too (publish.ReasonTooLarge); each before anything is sent.
// An envelope that validates goes whether or not it carries a payload or a payload_ref: a one-line
// message lives wholly in its payload_summary, and the listener builds every such message with no
// payload.

// ErrEnding is the error of a Send, a Suspend, a Follow or an Unfollow on a session that is ending,
// and of each Follow or Unfollow pending when the end begins.
var ErrEnding = errors.New("nativeclient: the session is ending")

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
	// Reason is the cause the catch-up service named with its unavailable answer to the
	// reservation, and empty where it named none or none came: sender_rate_limited for a sender
	// whose budget is empty, whose RetryAfter is the wait until the budget holds one message again.
	Reason listenerwire.CatchupRefusalReason
	Err    error
}

func (e *Unavailable) Error() string {
	return fmt.Sprintf("nativeclient: the send published nothing; send it again after %s: %v", e.RetryAfter, e.Err)
}

func (e *Unavailable) Unwrap() error { return e.Err }

// ReservationRefused is a send whose reservation the catch-up service refused with a code other
// than unavailable, Refusal as it answered it: nothing was published.
type ReservationRefused struct {
	Refusal listenerwire.CatchupRefusal
}

func (e *ReservationRefused) Error() string {
	return fmt.Sprintf("nativeclient: the catch-up service refused the send's reservation: %s", e.Refusal.Code)
}

// NewPublicationID draws the publication id of one logical send: 128 bits from the session's
// random source (SessionConfig.Random) as 32 lowercase hexadecimal characters, a message id
// (native.MsgIDPublicationID), by which its reservation and the stream's duplicate window both
// know the send. The caller passes the same id to every retry of the send. Draws on several
// goroutines read the source one at a time.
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
// to last; the file's doc names each step. It answers the stream's acknowledgement with the
// send's reservation (Sent), or why nothing was stored: a *publish.Refused or *publish.Outage as
// package publish names each answer of the stream, a *publish.Refused before anything was sent
// for an id that is not one NewPublicationID draws (ReasonPublicationID), an envelope that does
// not validate, a blank payload_summary among its failures, or names another topic
// (ReasonEnvelope), or a body past the source admission limit (ReasonTooLarge), an *Unavailable or
// *ReservationRefused for its reservation, and ErrClosed or ErrEnding for a session that sends no
// more. A failed publish of a counted send still returns its reservation in Sent. ctx bounds the
// reservation and the publish; the settle runs within the session's life and StoreAnswer, so a
// caller that stops waiting still settles what it reserved.
func (s *Session) Send(ctx context.Context, subject string, id native.PublicationID, env listenerwire.Envelope) (Sent, error) {
	if id.Kind != native.PublicationIDKindMsgID || !randomID(id.Text) {
		return Sent{}, &publish.Refused{Reason: publish.ReasonPublicationID, Subject: subject,
			Err: fmt.Errorf("%q is not a message id of 128 random bits as 32 lowercase hexadecimal characters", id.Text)}
	}
	body, err := publish.EnvelopeBody(subject, env)
	if err != nil {
		return Sent{}, &publish.Refused{Reason: publish.ReasonEnvelope, Subject: subject, Err: err}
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
	var reservation listenerwire.CatchupReserveResult
	if env.Source == agentSource {
		if reservation, err = s.reserve(ctx, on, id.Text, env.Source); err != nil {
			return Sent{}, err
		}
		sent.Counted = reservation.Counted
	}
	sent.Stored, err = on.link.Store(ctx, subject, id.Text, body)
	if sent.Counted {
		outcome := s.uncertain.outcome(id.Text, reservation.Instance, settleOutcome(err))
		sent.Settled, sent.Refunded = s.settle(on, id.Text, reservation.Instance, outcome)
		s.uncertain.settled(id.Text, reservation.Instance, outcome, sent.Settled)
	}
	return sent, err
}

// agentSource is the one envelope source the sender budget counts.
const agentSource = "agent"

// uncertainSends are the session's counted sends whose settle kept the charge, stored or
// uncertain, and got no answer, each by its publication id with the instance of its reservation.
// Such a settle can leave the reservation open, and a resend within the service's refill time
// reserves again under that instance, the attempt's one charge. The earlier attempt stored the
// message or may have, so the resend settles uncertain whatever its own answer: a refundable answer
// would give back the only charge of a stored message. An answered settle of the instance closes
// the reservation, and a reservation under another instance means the service dropped it as
// charged; either forgets it.
type uncertainSends struct {
	mu        sync.Mutex
	instances map[string]string
}

// outcome is what the settle of publicationID's attempt reserved under instance names: uncertain
// for a resend of an attempt the session holds, and answer, its own answer's (settleOutcome), for
// any other.
func (u *uncertainSends) outcome(publicationID, instance string, answer listenerwire.CatchupSettleOutcome) listenerwire.CatchupSettleOutcome {
	u.mu.Lock()
	defer u.mu.Unlock()
	if held, ok := u.instances[publicationID]; ok && held == instance {
		return listenerwire.CatchupSettleUncertain
	}
	return answer
}

// settled takes the settle of publicationID's attempt reserved under instance by outcome, and
// whether the catch-up service answered it.
func (u *uncertainSends) settled(publicationID, instance string, outcome listenerwire.CatchupSettleOutcome, answered bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if answered || (outcome != listenerwire.CatchupSettleStored && outcome != listenerwire.CatchupSettleUncertain) {
		delete(u.instances, publicationID)
		return
	}
	if u.instances == nil {
		u.instances = map[string]string{}
	}
	u.instances[publicationID] = instance
}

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

// reserve reserves the send of publicationID, whose envelope source is source, with the catch-up
// service on on's connection, and answers the reservation: whether it charged the sender's budget
// and, for one that did, the instance its settle names, which the catch-up decoder requires of a
// counted answer.
func (s *Session) reserve(ctx context.Context, on sendOn, publicationID, source string) (listenerwire.CatchupReserveResult, error) {
	var none listenerwire.CatchupReserveResult
	requestID := id.New()
	answer, err := serviceRequest(s, ctx, on, listenerwire.CatchupVerbReserve,
		listenerwire.CatchupReserveRequest{RequestID: requestID, PublicationID: publicationID, Source: source},
		requestID, func(a listenerwire.CatchupReserveAnswer) string { return a.RequestID })
	if err != nil {
		return none, &Unavailable{RetryAfter: DefaultRetry, Err: err}
	}
	switch ref := answer.Refusal; {
	case ref != nil && ref.Code == listenerwire.CatchupRefusalUnavailable:
		// The catch-up decoder takes an unavailable refusal only with its retry_after_ms.
		cause := errors.New("the catch-up service answered the reservation unavailable")
		if ref.Reason != "" {
			cause = fmt.Errorf("the catch-up service answered the reservation unavailable: %s", ref.Reason)
		}
		return none, &Unavailable{RetryAfter: retryWait(*ref.RetryAfterMs), Reason: ref.Reason, Err: cause}
	case ref != nil:
		return none, &ReservationRefused{Refusal: *ref}
	case answer.Result == nil:
		return none, &Unavailable{RetryAfter: DefaultRetry, Err: errors.New("the reservation's answer holds no result")}
	}
	return *answer.Result, nil
}

// settle settles the reservation of publicationID under instance, the one its counted
// reservation answered, by outcome on on's connection, and reports whether the catch-up service
// answered it and whether it gave the charge back. A settle that fails is counted, and the charge
// stays spent.
func (s *Session) settle(on sendOn, publicationID, instance string, outcome listenerwire.CatchupSettleOutcome) (settled, refunded bool) {
	requestID := id.New()
	answer, err := serviceRequest(s, s.ctx, on, listenerwire.CatchupVerbSettle,
		listenerwire.CatchupSettleRequest{RequestID: requestID, PublicationID: publicationID, Instance: instance, Outcome: outcome},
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

// A duplicate settles stored, never as a refundable duplicate: a session that holds no record of
// an earlier attempt (uncertainSends) cannot tell its own from another process's under the same
// session id, whose settle may never have reached catch-up, so a refund of the reused reservation
// could erase the publication's only charge.
func settleOutcome(err error) listenerwire.CatchupSettleOutcome {
	var refused *publish.Refused
	var outage *publish.Outage
	switch {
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
