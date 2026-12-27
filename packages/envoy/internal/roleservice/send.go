package roleservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

// SendRateLimited is the reason of an unavailable send whose session has used up its budget.
const SendRateLimited = "sender_rate_limited"

// SendRequest is a send that the program has checked: its caller may send, and its envelope names this
// role.
type SendRequest struct {
	Role, Project string
	// ID is the message id that the caller gave. A retry has the same one.
	ID string
	// Origin is the subject on which it was sent.
	Origin string
	// Mode is rolelease.ModeOrdinary or rolelease.ModeConnectedOnly.
	Mode     string
	Envelope []byte
	// SourceSession is stated by a caller that is no session, empty for none.
	SourceSession string
	// KnowsStored is as in rolelease.SendInput.
	KnowsStored bool
}

// SendAnswer is the answer of a send.
type SendAnswer struct {
	rolelease.SendAnswer
	// EventID is that of the stored message, for a send that was delivered or stored.
	EventID string
}

// Send stores one message for a role and answers what became of it. It is ErrListenerServes if a
// listener has to do it, and ErrInvalidSend if nobody can.
func (e *Engine) Send(ctx context.Context, by rolelease.Caller, ask SendRequest) (SendAnswer, error) {
	answer, err := e.send(ctx, by, ask)
	switch {
	case errors.Is(err, ErrListenerServes), errors.Is(err, ErrInvalidSend):
		return SendAnswer{}, err
	case err != nil:
		return SendAnswer{SendAnswer: rolelease.SendAnswer{Result: rolelease.SendUnavailable, RetryAfterMs: e.later(ctx, "send", ask.Role, err)}}, nil
	}
	return answer, nil
}

func (e *Engine) send(ctx context.Context, by rolelease.Caller, ask SendRequest) (SendAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return SendAnswer{}, fmt.Errorf("%w: %w", ErrInvalidSend, err)
	}
	ctx, end, group, err := e.begin(ctx, role, true)
	if err != nil {
		return SendAnswer{}, err
	}
	defer end()
	m, err := e.message(by, role, ask)
	if err != nil {
		return SendAnswer{}, err
	}
	if by.Kind == rolelease.CallerSession {
		wait, err := e.stores.Budget.Take(ctx, by.Session)
		if err != nil {
			return SendAnswer{}, fmt.Errorf("the budget of session %s: %w", by.Session, err)
		}
		if wait > 0 {
			return SendAnswer{SendAnswer: rolelease.SendAnswer{
				Result: rolelease.SendUnavailable, Reason: SendRateLimited, RetryAfterMs: uint64(max(wait.Milliseconds(), 1)),
			}}, nil
		}
	}
	in := rolelease.SendInput{By: by, Copy: m.record, Mode: ask.Mode, KnowsStored: ask.KnowsStored, Public: e.public(ctx)}
	if in.Mailbox, err = e.mail.Identity(ctx); err != nil {
		return SendAnswer{}, err
	}
	for range writeTries {
		recorded, revision, err := e.outcome(ctx, m.id)
		if err != nil {
			return SendAnswer{}, err
		}
		f, err := e.read(ctx, group, role, false)
		if err != nil {
			return SendAnswer{}, err
		}
		in.Facts, in.Recorded = f.Facts, recorded
		decision, err := e.store(ctx, &in, role, m)
		if err != nil {
			return SendAnswer{}, err
		}
		answer := SendAnswer{SendAnswer: decision.Answer}
		if answer.Result == rolelease.SendDelivered || answer.Result == rolelease.SendStored {
			answer.EventID = m.eventID
		}
		if decision.Record == nil {
			return answer, nil
		}
		landed, err := e.writeOutcome(ctx, m.id, *decision.Record, revision)
		if err != nil {
			return SendAnswer{}, err
		}
		if !landed {
			continue
		}
		if answer.EventID != "" {
			e.tellOf(ctx, group, role, m)
		}
		return answer, nil
	}
	return SendAnswer{}, errContended
}

// store decides a send, and stores its copy if the decision wants it. in then says that the copy is
// there.
func (e *Engine) store(ctx context.Context, in *rolelease.SendInput, role rolelease.Role, m message) (rolelease.SendDecision, error) {
	decision, err := e.decide(ctx, in, role, m)
	if err != nil || !decision.Store {
		return decision, err
	}
	meta, err := copyMeta(m.record)
	if err != nil {
		return rolelease.SendDecision{}, err
	}
	_, err = e.mail.Put(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.New{ID: rolemailbox.ID(m.id), Meta: meta, Body: m.body})
	if errors.Is(err, rolemailbox.ErrTooLarge) {
		in.TooLarge = true
		return e.decide(ctx, in, role, m)
	}
	in.Found = err == nil
	return decision, err
}

// decide looks for the copy before a refusal counts: an earlier try can have stored it and lost the
// answer.
func (e *Engine) decide(ctx context.Context, in *rolelease.SendInput, role rolelease.Role, m message) (rolelease.SendDecision, error) {
	decision := rolelease.Send(*in)
	if decision.Answer.Result != rolelease.SendRefused || in.Found {
		return decision, nil
	}
	_, err := e.mail.Find(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.ID(m.id))
	if errors.Is(err, rolemailbox.ErrGone) {
		return decision, nil
	}
	in.Found = err == nil
	return rolelease.Send(*in), err
}

// tellOf tells of a message that is stored now. It reads the facts again: a suspend mark can have come
// since the decision, and the pass that looked for mail then has not seen this copy. The copy's first time
// is the store's, so the copy is read too. The next pass repeats what fails here.
func (e *Engine) tellOf(ctx context.Context, group Group, role rolelease.Role, m message) {
	stored, err := e.mail.Find(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.ID(m.id))
	var f facts
	if err == nil {
		f, err = e.read(ctx, group, role, false)
	}
	if err == nil {
		err = e.nudge(ctx, f.Facts, []rolelease.Unread{{ID: m.id, First: stored.First, Copy: m.record}})
	}
	if err != nil && !errors.Is(err, rolemailbox.ErrGone) {
		e.logger.WarnContext(ctx, "nobody is told of a message until the next pass", "role", role.Key(), "copy", m.id, "error", err)
	}
}
