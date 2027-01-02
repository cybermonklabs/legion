package envoytest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Send is one message of Dispatch's to a session or to a role. Text is the one line that the envelope
// shows, and Payload the whole frame. Key is the idempotency key, and Post the event id of the post that a send to
// a role carries. Duplicate says that the stream held the
// message already.
type Send struct {
	Session            string
	Role               string
	Source             string
	Key, Text, Payload string
	Urgency            string
	ExpectsReply       contracts.ExpectsReply
	Subject            string
	PrivateTo          string
	ConnectedOnly      bool
	Direct             *listenerwire.DirectSend
	Duplicate          bool
	EventID            string
	Post               string
}

// Sends is each message that the stream took, in order, with each repeat of one.
func (e *Envoy) Sends() []Send {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.sends)
}

// SendsTo is those of Sends that went to session.
func (e *Envoy) SendsTo(session string) []Send {
	return slices.DeleteFunc(e.Sends(), func(send Send) bool { return send.Session != session })
}

// Targets is the session of each of Sends, sorted.
func (e *Envoy) Targets() []string {
	targets := []string{}
	for _, send := range e.Sends() {
		targets = append(targets, send.Session)
	}
	slices.Sort(targets)
	return targets
}

// Unavailable is the failure of a call that gets no answer: a bus that is away.
func Unavailable(words string) error {
	return &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: errors.New(words)}
}

// Refilling is the failure of a list whose copy is being filled, to be asked again after.
func Refilling(after time.Duration) error {
	return &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableRefilling, RetryAfter: after, Err: errors.New("the list is refilling")}
}

// BadRequest is the refusal of a request that the endpoint takes from nobody.
func BadRequest(words string) error { return &envoybus.ErrBadRequest{Words: words} }

// Unanswered is the failure of a question of AskResolve that went out and has no readable answer.
func Unanswered(words string) error { return &envoybus.ErrMayHaveActed{Err: errors.New(words)} }

// Unacknowledged is the failure of an AskStore that the stream may have taken.
func Unacknowledged() error { return envoybus.ErrUnacknowledged }

type outcomeError struct {
	answer listenerwire.SendsResolveAnswer
}

func (e outcomeError) Error() string { return e.answer.Outcome + ": " + e.answer.Error }

// Outcome is, as the error of a hook at AskResolve, the endpoint's answer to the send: one of
// listenerwire.DispatchOutcomeConnected and the others, with its words where that outcome has some.
func Outcome(outcome, words string) error {
	return outcomeError{listenerwire.SendsResolveAnswer{Outcome: outcome, Error: words}}
}

// Refused is the endpoint's refusal of a send, in words.
func Refused(words string) error { return Outcome(listenerwire.DispatchOutcomeRefused, words) }

// NoSession is the endpoint's answer to a send to a session that it does not know.
func NoSession(session string) error {
	return Outcome(listenerwire.DispatchOutcomeUnknown, contracts.NoLiveSession+" "+session)
}

func (s endpoints) Resolve(ctx context.Context, request listenerwire.SendsResolveRequest, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error) {
	ctx, done := s.serve(ctx)
	defer done()
	if limitPassed != nil && limitPassed() {
		return listenerwire.SendsResolveAnswer{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: envoybus.ErrLimitPassed}
	}
	send := Send{
		Session: request.SessionID, Key: strings.TrimPrefix(request.Envelope.DedupeKey, contracts.AgentSendDedupeKey(request.SessionID, "")),
		Source: request.Envelope.Source, Text: request.Envelope.PayloadSummary, Payload: request.Envelope.Payload, Urgency: request.Envelope.Urgency,
		ExpectsReply: request.Envelope.ExpectsReply, Subject: request.Subject, ConnectedOnly: request.ConnectedOnly,
		Direct: request.DirectSend, EventID: request.Envelope.EventID,
	}
	if request.Project != nil {
		send.PrivateTo = *request.Project
	}
	e := s.envoy
	e.mu.Lock()
	e.resolved[send.EventID] = send
	e.mu.Unlock()
	var outcome outcomeError
	if err := e.begin(ctx, Call{Ask: AskResolve, Sessions: []string{send.Session}, Send: &send}); errors.As(err, &outcome) {
		return outcome.answer, nil
	} else if err != nil {
		return listenerwire.SendsResolveAnswer{}, err
	}
	session, known := e.session(send.Session)
	switch state := session.resolved(s.clock.Now()); {
	case known && session.refuses(request.Project):
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOutsideProjects}, nil
	case known && session.HandsOff && request.Handoff:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeHandedOff}, nil
	case !known, state == listenerwire.ResolvedUnknown, state == listenerwire.ResolvedGone:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeUnknown, Error: contracts.NoLiveSession + " " + send.Session}, nil
	case state == listenerwire.ResolvedStopped:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeStopped}, nil
	}
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeConnected}, nil
}

// PublishStoredAck keeps each message once by its publication id, as the stream does.
func (s endpoints) PublishStoredAck(ctx context.Context, _ string, item listenerwire.Envelope, id string) (envoybus.StoredAck, error) {
	ctx, done := s.serve(ctx)
	defer done()
	e := s.envoy
	e.mu.Lock()
	send := e.resolved[item.EventID]
	e.mu.Unlock()
	if err := e.begin(ctx, Call{Ask: AskStore, Sessions: []string{send.Session}, Send: &send}); err != nil {
		return envoybus.StoredAck{}, err
	}
	e.mu.Lock()
	send = e.keepLocked(send, id)
	sequence, landed := uint64(len(e.sends)), e.landed
	e.mu.Unlock()
	if landed != nil {
		if err := landed(ctx, send); err != nil {
			return envoybus.StoredAck{}, ended(ctx, Call{Ask: AskStore}, err)
		}
	}
	return envoybus.StoredAck{Sequence: sequence, Duplicate: send.Duplicate}, nil
}

func (e *Envoy) keepLocked(send Send, id string) Send {
	send.Duplicate = e.stored[id] || e.held[send.Session]
	e.stored[id] = true
	e.sends = append(e.sends, send)
	return send
}

// Stored adds to Sends what a stream of the test's own took under id. No hook sees it. A message that no
// question of AskResolve named before is no send, and is left out.
func (e *Envoy) Stored(item listenerwire.Envelope, id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if send, asked := e.resolved[item.EventID]; asked {
		e.keepLocked(send, id)
	}
}

func (s endpoints) PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, id string, _ listenerwire.DirectSend, _ string) (envoybus.StoredAck, error) {
	return s.PublishStoredAck(ctx, subject, item, id)
}

func (endpoints) RecordDirectSendOrigin(context.Context, envoybus.DirectSendAttempt, envoybus.DirectSendPublication, envoybus.StoredAck) error {
	return nil
}

// Frames is the payload of each of sends, read as an F.
func Frames[F any](t testing.TB, sends []Send) []F {
	t.Helper()
	frames := make([]F, len(sends))
	for i, send := range sends {
		if err := json.Unmarshal([]byte(send.Payload), &frames[i]); err != nil {
			t.Fatalf("decode the payload of the send to %s: %v: %s", send.Session, err, send.Payload)
		}
	}
	return frames
}
