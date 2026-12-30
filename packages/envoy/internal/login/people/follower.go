package people

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
)

const (
	askLasts   = 3 * time.Second
	storeLasts = 5 * time.Second
)

// Follower asks Dispatch for its access list by Ask, one question at a time, and has Store apply each
// answer that Keys verify. Every process of the login runs one over the same database. An error of Ask
// that wraps a Cause counts under it in Metrics, and any other as NoAnswer.
type Follower struct {
	Store   Store
	Keys    accesswire.Keys
	Ask     func(ctx context.Context, question accesswire.Question) (accesswire.Answer, error)
	Clock   clock.Clock
	Log     *slog.Logger
	Metrics *Metrics

	failing, contradicted bool
}

// Run asks until ctx ends. Between two questions it waits as long as the answer says, and
// accesswire.MaxWait where none was usable. A question ends after 3 seconds, so one that hangs leaves time
// for the next within the ten seconds of a cut. No wait moves a deadline, since the contact counts from
// the send of a question.
//
// Before each question it has the cuts begin that a process left behind which ended after Apply, and it
// asks nothing until they have. While no answer renews the contact, it stores its loss once that is due.
func (f *Follower) Run(ctx context.Context) {
	for {
		applied, err := f.round(ctx)
		if err != nil || !applied.Outcome.RenewsContact() {
			err = errors.Join(err, f.expire(ctx))
		}
		if ctx.Err() != nil {
			return
		}
		f.Metrics.count(applied.Outcome, err)
		f.tell(applied.Outcome, err)
		wait := applied.Wait
		if err != nil {
			wait = accesswire.MaxWait
		}
		if f.Clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

func (f *Follower) round(ctx context.Context) (Applied, error) {
	pending, err := f.begin(ctx)
	if err != nil {
		return Applied{}, err
	}
	asking, cancel := f.Clock.WithTimeout(ctx, askLasts)
	defer cancel()
	answer, err := f.Ask(asking, pending.Question)
	if err != nil {
		if _, known := errors.AsType[Cause](err); !known {
			err = fmt.Errorf("%w: %w", NoAnswer, err)
		}
		return Applied{}, err
	}
	storing, cancel := f.Clock.WithTimeout(ctx, storeLasts)
	defer cancel()
	applied, err := f.Store.Apply(storing, pending, answer, f.Keys)
	f.Metrics.contactAt(applied.ContactAt)
	return applied, err
}

func (f *Follower) begin(ctx context.Context) (Pending, error) {
	reading, cancel := f.Clock.WithTimeout(ctx, storeLasts)
	defer cancel()
	if err := f.Store.ResumeCuts(reading); err != nil {
		return Pending{}, err
	}
	pending, err := f.Store.BeginRead(reading)
	f.Metrics.contactAt(pending.ContactAt)
	return pending, err
}

func (f *Follower) expire(ctx context.Context) error {
	storing, cancel := f.Clock.WithTimeout(ctx, storeLasts)
	defer cancel()
	_, err := f.Store.ExpireContact(storing)
	return err
}

func (f *Follower) tell(outcome accesswire.Outcome, err error) {
	switch {
	case outcome.Alerts():
		if !f.contradicted {
			f.Log.Error("people: Dispatch's answer contradicts the applied access list, which stays: an operator has to look", "outcome", string(outcome))
		}
		f.contradicted = true
	case err != nil || outcome == accesswire.Unknown:
		if !f.failing {
			f.Log.Warn("people: Dispatch's access list is not confirmed, so the applied one counts for ten minutes from the last confirmed question", "outcome", string(outcome), "error", err)
		}
		f.failing = true
	case outcome.RenewsContact():
		if f.failing || f.contradicted {
			f.Log.Info("people: Dispatch's access list is confirmed again", "outcome", string(outcome))
		}
		f.failing, f.contradicted = false, false
	}
}
