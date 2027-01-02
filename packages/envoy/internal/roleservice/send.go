package roleservice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// SendRateLimited is the reason of an unavailable send whose session has reached its limit.
const SendRateLimited = "sender_rate_limited"

// SendRequest is a send that the program has checked: its caller may send, and its envelope names this
// role and the caller's own source. FromListener says that a listener passes the send on for its caller. Only
// then does the stored message keep the sender that the envelope states, title and roles included, and only
// where that names the caller's own session. Else a session's message names its session alone.
type SendRequest struct {
	Role, Project string
	ID            string
	Origin        string
	Mode          string
	Envelope      []byte
	FromListener  bool
}

var errMaybeStored = errors.New("the message can be stored")

// Send stores one message for a role and answers what became of it. It is ErrListenerServes if a
// listener has to do it, and ErrInvalidSend if nobody can. A send that is unavailable for the reason
// native.RoleUnavailableMaybeStored can have stored its message, and one without that reason has not.
//
// Where the store does not confirm the message, Send looks for it at the leader and then tries again under the same id,
// as long as its caller waits. The first put can still land after that look, so a refusal by a later try is no answer.
// Nor is ErrListenerServes, since the listener can refuse what is stored here: the caller's next try goes to the listener.
// The id decides the pause before the next try, one to five milliseconds: many senders do not come back at one moment,
// and a test can play an order of calls again.
func (e *Engine) Send(ctx context.Context, by rolelease.Caller, ask SendRequest) (rolelease.SendAnswer, error) {
	charge := sync.OnceValue(func() time.Duration {
		if by.Kind != rolelease.CallerSession || e.charge == nil {
			return 0
		}
		return e.charge(by.Session)
	})
	waits, end := context.WithTimeout(ctx, StopWait)
	defer end()
	lost := lostPut{waits: waits}
	answer, err := afterStop(ctx, e, func() (rolelease.SendAnswer, error) { return e.send(ctx, by, ask, charge, &lost) })
	maybeStored := lost.met || errors.Is(err, errMaybeStored)
	switch {
	case errors.Is(err, ErrListenerServes) && !maybeStored, errors.Is(err, ErrInvalidSend):
		return rolelease.SendAnswer{}, err
	case err != nil:
		e.later(ctx, "send", ask.Role, err)
		answer = rolelease.SendAnswer{Result: rolelease.SendUnavailable, RetryAfterMs: native.RoleUnavailableRetryMS}
		if maybeStored {
			answer.Reason = native.RoleUnavailableMaybeStored
			passedOn(ctx).maybeDone()
		}
		return answer, nil
	}
	return answer, nil
}

type lostPut struct {
	waits context.Context
	met   bool
}

func (e *Engine) send(ctx context.Context, by rolelease.Caller, ask SendRequest, charge func() time.Duration, lost *lostPut) (rolelease.SendAnswer, error) {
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
	m, err := newMessage(by, role, public, ask, e.now())
	if err != nil {
		return rolelease.SendAnswer{}, err
	}
	if by.Reaches(role.Project) {
		if wait := charge(); wait > 0 {
			return rolelease.SendAnswer{
				Result: rolelease.SendUnavailable, Reason: SendRateLimited, RetryAfterMs: uint64(max(wait.Milliseconds(), 1)),
			}, nil
		}
	}
	in := rolelease.SendInput{By: by, Copy: m.record, Mode: ask.Mode, Delivery: m.asks, Words: m.words, EventID: m.eventID, Sent: sentOf(m.record, m.body), Public: public}
	if in.Mailbox, err = e.mail.Identity(ctx, rolemailbox.Name(role.Mailbox())); err != nil {
		return rolelease.SendAnswer{}, err
	}
	for range writeTries {
		answer, landed, err := e.try(ctx, group, role, m, &in)
		if errors.Is(err, errMaybeStored) {
			if lost.met = true; e.looksForIt(lost.waits, role, m) {
				continue
			}
		}
		switch {
		case lost.met && !in.Found && err == nil && (answer.Result == rolelease.SendRefused || answer.Result == rolelease.SendUnavailable):
			err = fmt.Errorf("%w: one try got no answer, and the next one was %s", errMaybeStored, answer.Result)
		case in.Found && err != nil:
			err = fmt.Errorf("%w: %w", errMaybeStored, err)
		case in.Found && answer.Result == rolelease.SendUnavailable:
			answer.Reason = native.RoleUnavailableMaybeStored
		}
		if landed || err != nil {
			return answer, err
		}
	}
	if in.Found {
		return rolelease.SendAnswer{}, fmt.Errorf("%w: %w", errMaybeStored, errContended)
	}
	return rolelease.SendAnswer{}, errContended
}

func (e *Engine) looksForIt(ctx context.Context, role rolelease.Role, m message) (answered bool) {
	box := rolemailbox.Name(role.Mailbox())
	if _, err := e.mail.Find(ctx, box, rolemailbox.ID(m.id)); err != nil && !errors.Is(err, rolemailbox.ErrGone) {
		return false
	}
	e.mailCutoffs.Delete(box)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Duration(1+m.id[0]%5) * time.Millisecond):
		return true
	}
}

func (e *Engine) try(ctx context.Context, group Group, role rolelease.Role, m message, in *rolelease.SendInput) (answer rolelease.SendAnswer, landed bool, err error) {
	recorded, revision, err := e.outcome(ctx, m.id)
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	lease, record, err := e.lease(ctx, role)
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	box := rolemailbox.Name(role.Mailbox())
	cutoff, err := e.mailCutoff(ctx, box, group)
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	seen, err := e.goesOn(ctx, rolelease.ActMessage, sight{role: role, group: group, cutoff: rolelease.Cutoff{Known: true, Number: cutoff.Number}})
	if err != nil {
		e.mailCutoffs.CompareAndDelete(box, cutoff)
		return rolelease.SendAnswer{}, false, err
	}
	in.Facts, in.Recorded = e.factsOn(ctx, seen.group, lease, record), recorded
	decision, err := e.store(ctx, in, role, m, cutoff)
	if errors.Is(err, rolemailbox.ErrCutOff) {
		e.mailCutoffs.CompareAndDelete(box, cutoff)
		return rolelease.SendAnswer{}, false, nil
	}
	if err != nil {
		return rolelease.SendAnswer{}, false, err
	}
	answer = decision.Answer
	if !in.Found && answer.Result != rolelease.SendUnavailable {
		if _, err := e.goesOnByLease(ctx, rolelease.ActAnswer, role, seen.group); err != nil {
			return rolelease.SendAnswer{}, false, err
		}
	}
	if decision.Record == nil {
		heard := answer.Result != rolelease.SendRefused && answer.Result != rolelease.SendUnavailable
		if recorded.EndedIn(in.Mailbox) && (heard || in.Found) {
			e.finish(ctx, group, role, m)
		}
		return answer, true, nil
	}
	if landed, err = e.writeOutcome(ctx, m.id, *decision.Record, revision); landed && answer.EventID != "" {
		e.tellOf(ctx, group, role, m)
	}
	return answer, landed, err
}

func (e *Engine) store(ctx context.Context, in *rolelease.SendInput, role rolelease.Role, m message, read rolemailbox.Cutoff) (rolelease.SendDecision, error) {
	decision, err := e.decide(ctx, in, role, m)
	if err != nil || !decision.Store {
		return decision, err
	}
	meta, err := rolerecord.Meta(m.record)
	if err != nil {
		return rolelease.SendDecision{}, err
	}
	there, err := e.mail.Put(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.ID(m.id), meta, m.body, read)
	switch {
	case errors.Is(err, rolemailbox.ErrTooLarge):
		in.TooLarge = true
		return e.decide(ctx, in, role, m)
	case errors.Is(err, rolemailbox.ErrCutOff):
		return rolelease.SendDecision{}, err
	}
	if there != nil {
		finds(in, role, *there)
		return rolelease.Send(*in), nil
	}
	if err != nil && !errors.Is(err, rolemailbox.ErrFull) {
		err = fmt.Errorf("%w: %w", errMaybeStored, err)
	}
	in.Found = err == nil
	if in.Found && !m.record.Placed {
		e.signals.unplaced.Inc()
		e.logger.ErrorContext(ctx, "a role message is stored whose projects cannot be read, so nobody gets it",
			"role", role.Key(), "copy", m.id, "event_id", m.eventID,
			"caller_kind", m.record.From.Kind, "caller", cmp.Or(m.record.From.Session, m.record.From.Principal))
	}
	return decision, err
}

func finds(in *rolelease.SendInput, role rolelease.Role, there rolemailbox.Copy) {
	in.Found, in.There, in.Sent = true, wordsOf(role, there.Body), nil
	if item, err := rolerecord.Text(there.Body); err == nil {
		in.ThereEventID = item.EventID
	}
	if record, err := copyRecord(there); err == nil {
		in.Sent = sentOf(record, there.Body)
	}
}

func sentOf(record rolelease.CopyRecord, body []byte) *rolelease.Sent {
	item, err := rolerecord.Text(body)
	if err != nil || item.DedupeKey == "" {
		return nil
	}
	return new(record.Sent(item.DedupeKey, item.SourceEventID))
}

func (e *Engine) finish(ctx context.Context, group Group, role rolelease.Role, m message) {
	if err := e.mail.Finish(ctx, rolemailbox.Name(role.Mailbox()), e.ender(role, group.note().Side), rolemailbox.ID(m.id)); err != nil {
		e.logger.WarnContext(ctx, "the end of a message waits for a later call", "role", role.Key(), "copy", m.id, "error", err)
	}
}

func (e *Engine) decide(ctx context.Context, in *rolelease.SendInput, role rolelease.Role, m message) (rolelease.SendDecision, error) {
	decision := rolelease.Send(*in)
	if decision.Answer.Result != rolelease.SendRefused || in.Found {
		return decision, nil
	}
	there, err := e.mail.Find(ctx, rolemailbox.Name(role.Mailbox()), rolemailbox.ID(m.id))
	if errors.Is(err, rolemailbox.ErrGone) {
		return decision, nil
	}
	if err == nil {
		finds(in, role, there)
	}
	return rolelease.Send(*in), err
}

func (e *Engine) tellOf(ctx context.Context, group Group, role rolelease.Role, m message) {
	f, _, err := e.facts(ctx, group, role)
	if err == nil {
		err = e.nudge(ctx, f, []rolelease.Unread{{ID: m.id, Mentions: m.record.Mentions}})
	}
	if err != nil {
		e.logger.WarnContext(ctx, "nobody is told of a message until the next pass", "role", role.Key(), "copy", m.id, "error", err)
	}
}
