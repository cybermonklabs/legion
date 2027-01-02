package roleservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// SendRateLimited is the reason of an unavailable send whose session has reached its limit.
const SendRateLimited = "sender_rate_limited"

// SendRequest is a send that the program has checked: its caller may send, and its envelope names this
// role and the caller's own source.
type SendRequest struct {
	Role, Project string
	ID            string
	Origin        string
	Mode          string
	Envelope      []byte
	KnowsStored   bool
}

// SendAnswer is the answer of a send.
type SendAnswer struct {
	rolelease.SendAnswer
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
		e.later(ctx, "send", ask.Role, err)
		return SendAnswer{SendAnswer: rolelease.SendAnswer{Result: rolelease.SendUnavailable, RetryAfterMs: native.RoleUnavailableRetryMS}}, nil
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
	public := e.public(ctx)
	m, err := newMessage(by, role, public, ask, e.now())
	if err != nil {
		return SendAnswer{}, err
	}
	if by.Kind == rolelease.CallerSession && e.charge != nil && by.Reaches(role.Project) {
		if wait := e.charge(by.Session); wait > 0 {
			return SendAnswer{SendAnswer: rolelease.SendAnswer{
				Result: rolelease.SendUnavailable, Reason: SendRateLimited, RetryAfterMs: uint64(max(wait.Milliseconds(), 1)),
			}}, nil
		}
	}
	in := rolelease.SendInput{By: by, Copy: m.record, Mode: ask.Mode, Delivery: m.asks, KnowsStored: ask.KnowsStored, Public: public}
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
			if ended(recorded, in.Mailbox) && answer.Result != rolelease.SendRefused && answer.Result != rolelease.SendUnavailable {
				e.finish(ctx, role, m)
			}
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

func (e *Engine) store(ctx context.Context, in *rolelease.SendInput, role rolelease.Role, m message) (rolelease.SendDecision, error) {
	decision, err := e.decide(ctx, in, role, m)
	if err != nil || !decision.Store {
		return decision, err
	}
	meta, err := copyMeta(m.record)
	if err != nil {
		return rolelease.SendDecision{}, err
	}
	err = e.mail.Put(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.ID(m.id), meta, m.body)
	if errors.Is(err, rolemailbox.ErrTooLarge) {
		in.TooLarge = true
		return e.decide(ctx, in, role, m)
	}
	in.Found = err == nil
	return decision, err
}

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

func ended(recorded *rolelease.Outcome, mailbox string) bool {
	return recorded != nil && recorded.Mailbox == mailbox && recorded.Ended != ""
}

func (e *Engine) finish(ctx context.Context, role rolelease.Role, m message) {
	if err := e.mail.Finish(ctx, rolemailbox.Name(role.Mailbox()), e.ender(role), rolemailbox.ID(m.id)); err != nil {
		e.logger.WarnContext(ctx, "the end of a message waits for a later call", "role", role.Key(), "copy", m.id, "error", err)
	}
}

func (e *Engine) tellOf(ctx context.Context, group Group, role rolelease.Role, m message) {
	f, err := e.read(ctx, group, role, false)
	if err == nil {
		var publications map[string]*listenerwire.KeptRolePublication
		if listenerwire.CanCarryKeptPublication(role.Key()) && m.record.From.Kind == rolelease.CallerSession {
			if copy, err := e.mail.Find(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.ID(m.id)); err == nil {
				note := waitingRolePublication{Session: m.record.From.Session}
				publications = map[string]*listenerwire.KeptRolePublication{m.id: note.proof(m.id, copy.First)}
			}
		}
		err = e.nudge(ctx, f.Facts, []rolelease.Unread{{ID: m.id, Mentions: m.record.Mentions}}, publications)
	}
	if err != nil {
		e.logger.WarnContext(ctx, "nobody is told of a message until the next pass", "role", role.Key(), "copy", m.id, "error", err)
	}
}
