package roleservice

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/rolemailbox"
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
}

var errMaybeStored = errors.New("the message can be stored")

// Send stores one message for a role and answers what became of it. It is ErrListenerServes if a
// listener has to do it, and ErrInvalidSend if nobody can. A send that is unavailable for the reason
// native.RoleUnavailableMaybeStored can have stored its message, and one without that reason has not.
func (e *Engine) Send(ctx context.Context, by rolelease.Caller, ask SendRequest) (rolelease.SendAnswer, error) {
	answer, err := e.send(ctx, by, ask)
	switch {
	case errors.Is(err, ErrListenerServes), errors.Is(err, ErrInvalidSend):
		return rolelease.SendAnswer{}, err
	case err != nil:
		e.later(ctx, "send", ask.Role, err)
		answer = rolelease.SendAnswer{Result: rolelease.SendUnavailable, RetryAfterMs: native.RoleUnavailableRetryMS}
		if errors.Is(err, errMaybeStored) {
			answer.Reason = native.RoleUnavailableMaybeStored
		}
		return answer, nil
	}
	return answer, nil
}

func (e *Engine) send(ctx context.Context, by rolelease.Caller, ask SendRequest) (rolelease.SendAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return rolelease.SendAnswer{}, fmt.Errorf("%w: %w", ErrInvalidSend, err)
	}
	ctx, end, group, err := e.begin(ctx, role, true)
	if err != nil {
		return rolelease.SendAnswer{}, err
	}
	defer end()
	public := e.public(ctx)
	m, err := newMessage(by, role, public, ask, e.now(), 0)
	if err != nil {
		return rolelease.SendAnswer{}, err
	}
	if by.Kind == rolelease.CallerSession && e.charge != nil && by.Reaches(role.Project) {
		if wait := e.charge(by.Session); wait > 0 {
			return rolelease.SendAnswer{
				Result: rolelease.SendUnavailable, Reason: SendRateLimited, RetryAfterMs: uint64(max(wait.Milliseconds(), 1)),
			}, nil
		}
	}
	c := &sendCall{Engine: e, group: group, role: role, first: m, anew: map[uint64]message{}, newCopy: func(after uint64) (message, error) {
		return newMessage(by, role, public, ask, e.now(), after)
	}}
	c.in = rolelease.SendInput{By: by, Mode: ask.Mode, Public: public}
	if c.in.Mailbox, err = e.mail.Identity(ctx, rolemailbox.Name(role.Mailbox())); err != nil {
		return rolelease.SendAnswer{}, err
	}
	for range writeTries {
		answer, landed, err := c.try(ctx)
		switch {
		case c.mayBeStored() && err != nil:
			err = fmt.Errorf("%w: %w", errMaybeStored, err)
		case c.mayBeStored() && answer.Result == rolelease.SendUnavailable:
			answer.Reason = native.RoleUnavailableMaybeStored
		}
		if landed || err != nil {
			return answer, err
		}
	}
	if c.mayBeStored() {
		return rolelease.SendAnswer{}, fmt.Errorf("%w: %w", errMaybeStored, errContended)
	}
	return rolelease.SendAnswer{}, errContended
}

// sendCall is one call of Send: the input of its decisions, the first copy of its message, and each new copy
// that it decided for (rolelease.Send). Found, TooLarge, There and ThereEventID of the input speak of the copy
// named at, and stored says that a copy that the call decided for before was in the mailbox.
type sendCall struct {
	*Engine
	group   Group
	role    rolelease.Role
	in      rolelease.SendInput
	first   message
	anew    map[uint64]message
	newCopy func(after uint64) (message, error)
	at      string
	stored  bool
}

func (c *sendCall) mayBeStored() bool { return c.stored || c.in.Found }

// try decides the send once and writes what the decision needs. It has not landed, and has no error, where a
// write found that another call wrote first, so the next try reads again.
//
// A new copy is named in the outcome of the first copy, with the sessions that confirmed the copies before,
// before it is stored, and its outcome is written after that. A try that stops between the two leaves a new
// copy that is named and has no outcome. The next repeat decides it as a copy that has none, unless one of
// those sessions holds the role: then it hears the answer of the first copy (rolelease.Send).
func (c *sendCall) try(ctx context.Context) (rolelease.SendAnswer, bool, error) {
	firstOutcome, firstRevision, err := c.outcome(ctx, c.first.id)
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	f, _, err := c.read(ctx, c.group, c.role)
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	c.in.Facts = f
	m, recorded, revision := c.first, firstOutcome, firstRevision
	c.in.First = nil
	if o := firstOutcome; o != nil && o.Mailbox == c.in.Mailbox && o.Renewed != 0 {
		c.in.First = o
		if m, recorded, revision, err = c.copyAfter(ctx, o.Renewed); err != nil {
			return rolelease.SendAnswer{}, false, err
		}
	}
	decision, err := c.decide(ctx, m, recorded)
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	replaced := m
	if after := decision.Renew; after != 0 {
		named := *firstOutcome
		named.Renewed, named.ReadBefore = after, decision.ReadBefore
		if m, recorded, revision, err = c.copyAfter(ctx, after); err != nil {
			return rolelease.SendAnswer{}, false, err
		}
		c.in.First = &named
		if decision, err = c.decide(ctx, m, recorded); err != nil || decision.Renew != 0 {
			return rolelease.SendAnswer{}, false, err
		}
		if decision.Record != nil {
			if landed, err := c.writeOutcome(ctx, c.first.id, named, firstRevision); err != nil || !landed {
				return rolelease.SendAnswer{}, false, err
			}
		}
	}
	if decision, err = c.store(ctx, m, decision); err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	answer := decision.Answer
	if decision.FromFirst && (answer.Result == rolelease.SendDelivered || answer.Result == rolelease.SendStored) {
		answer.EventID = cmp.Or(answer.EventID, c.first.eventID)
	}
	heard := answer.Result != rolelease.SendRefused && answer.Result != rolelease.SendUnavailable
	if decision.Record == nil {
		if recorded.EndedIn(c.in.Mailbox) && (heard || c.in.Found) {
			c.finish(ctx, c.group, c.role, m)
		}
	} else if landed, err := c.writeOutcome(ctx, m.id, *decision.Record, revision); err != nil || !landed {
		return answer, landed, err
	}
	if replaced.id != m.id && heard {
		c.finish(ctx, c.group, c.role, replaced)
	}
	if decision.Record != nil && answer.EventID != "" {
		c.tellOf(ctx, c.group, c.role, m)
	}
	return answer, true, nil
}

// copyAfter is the new copy after the receipt under this epoch, with its outcome.
func (c *sendCall) copyAfter(ctx context.Context, epoch uint64) (message, *rolelease.Outcome, uint64, error) {
	m, made := c.anew[epoch]
	if !made {
		var err error
		if m, err = c.newCopy(epoch); err != nil {
			return message{}, nil, 0, err
		}
		c.anew[epoch] = m
	}
	recorded, revision, err := c.outcome(ctx, m.id)
	return m, recorded, revision, err
}

func (c *sendCall) store(ctx context.Context, m message, decision rolelease.SendDecision) (rolelease.SendDecision, error) {
	if !decision.Store {
		return decision, nil
	}
	meta, err := copyMeta(m.record)
	if err != nil {
		return rolelease.SendDecision{}, err
	}
	there, err := c.mail.Put(ctx, rolemailbox.Name(c.role.Mailbox()), rolemailbox.ID(m.id), meta, m.body)
	if errors.Is(err, rolemailbox.ErrTooLarge) {
		c.in.TooLarge = true
		return c.decide(ctx, m, c.in.Recorded)
	}
	if there != nil {
		finds(&c.in, c.role, *there)
		return rolelease.Send(c.in), nil
	}
	if err != nil && !errors.Is(err, rolemailbox.ErrFull) {
		err = fmt.Errorf("%w: %w", errMaybeStored, err)
	}
	c.in.Found = err == nil
	if c.in.Found && !m.record.Placed {
		c.signals.unplaced.Inc()
		c.logger.ErrorContext(ctx, "a role message is stored whose projects cannot be read, so nobody gets it",
			"role", c.role.Key(), "copy", m.id, "event_id", m.eventID,
			"caller_kind", m.record.From.Kind, "caller", cmp.Or(m.record.From.Session, m.record.From.Principal))
	}
	return decision, err
}

func finds(in *rolelease.SendInput, role rolelease.Role, there rolemailbox.Copy) {
	in.Found, in.There = true, wordsOf(role, there.Body)
	if item, err := storedText(there.Body); err == nil {
		in.ThereEventID = item.EventID
	}
}

func (e *Engine) finish(ctx context.Context, group Group, role rolelease.Role, m message) {
	if err := e.mail.Finish(ctx, rolemailbox.Name(role.Mailbox()), e.ender(role, group.Side), rolemailbox.ID(m.id)); err != nil {
		e.logger.WarnContext(ctx, "the end of a message waits for a later call", "role", role.Key(), "copy", m.id, "error", err)
	}
}

// decide decides the send for copy m, whose outcome is recorded. Found, TooLarge, There and ThereEventID speak
// of one copy, so they start again for another one: a second Put of a copy keeps it as it is.
func (c *sendCall) decide(ctx context.Context, m message, recorded *rolelease.Outcome) (rolelease.SendDecision, error) {
	if m.id != c.at {
		c.stored = c.mayBeStored()
		c.in.Found, c.in.TooLarge, c.in.There, c.in.ThereEventID, c.at = false, false, "", "", m.id
	}
	c.in.Copy, c.in.Delivery, c.in.Words, c.in.EventID, c.in.Recorded = m.record, m.asks, m.words, m.eventID, recorded
	decision := rolelease.Send(c.in)
	if decision.Answer.Result != rolelease.SendRefused || c.in.Found {
		return decision, nil
	}
	there, err := c.mail.Find(ctx, rolemailbox.Name(c.role.Mailbox()), rolemailbox.ID(m.id))
	if errors.Is(err, rolemailbox.ErrGone) {
		return decision, nil
	}
	if err == nil {
		finds(&c.in, c.role, there)
	}
	return rolelease.Send(c.in), err
}

func (e *Engine) tellOf(ctx context.Context, group Group, role rolelease.Role, m message) {
	f, _, err := e.read(ctx, group, role)
	if err == nil {
		err = e.nudge(ctx, f, []rolelease.Unread{{ID: m.id, Mentions: m.record.Mentions}})
	}
	if err != nil {
		e.logger.WarnContext(ctx, "nobody is told of a message until the next pass", "role", role.Key(), "copy", m.id, "error", err)
	}
}
