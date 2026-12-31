package asking

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Snooze puts an ask off for a person until a time, or no longer where until is nil. It returns the
// time as stored, with the event to publish, or none where nothing changed.
func (a *Asks) Snooze(ctx context.Context, askID string, until *time.Time, who model.Actor) (time.Time, []model.Event, error) {
	tx, err := a.Server.Begin(ctx)
	if err != nil {
		return time.Time{}, nil, err
	}
	defer tx.Rollback(ctx)
	stored, change, err := a.SnoozeIn(ctx, tx, askID, until, who)
	if err != nil {
		return time.Time{}, nil, err
	}
	var events []model.Event
	if change != nil {
		event, err := a.Events.Append(ctx, tx, *change)
		if err != nil {
			return time.Time{}, nil, err
		}
		events = append(events, event)
	}
	return stored, events, tx.Commit(ctx)
}

// SnoozeIn is Snooze in the transaction of a larger change, which appends the event that it returns.
func (a *Asks) SnoozeIn(ctx context.Context, tx store.Tx, askID string, until *time.Time, who model.Actor) (stored time.Time, change *model.Event, err error) {
	target, err := asks.SnoozeTargetUnchecked(ctx, tx, askID, until)
	switch {
	case err != nil:
		return time.Time{}, nil, err
	case until != nil && !target.Future:
		return time.Time{}, nil, apicode.Refuse(apicode.SnoozeInput, "snoozed_until must be in the future")
	case until != nil && target.Project == nil:
		return time.Time{}, nil, apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	case target.Project == nil:
		return time.Time{}, nil, nil
	}
	project, login := *target.Project, model.CanonicalLogin(who.ID)
	lock, err := store.HoldOwner(ctx, tx, store.ProjectOwner(project))
	if err != nil {
		return time.Time{}, nil, err
	}
	var changed bool
	if until == nil {
		changed, err = asks.Unsnooze(ctx, tx, lock, project, login, askID)
	} else {
		var previous *time.Time
		stored, previous, err = asks.Snooze(ctx, tx, lock, project, login, askID, *until)
		changed = previous == nil || !previous.Equal(stored)
	}
	if errors.Is(err, asks.ErrNone) {
		err = apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil || !changed {
		return stored, nil, err
	}
	return stored, &model.Event{
		ProjectKey: &project, Type: "user_state.updated", Actor: who,
		Payload: map[string]any{"login": login, "changed": []string{"snoozed"}},
	}, nil
}

// Agreement is what a person's mark on an answer came to.
type Agreement struct {
	AnswerEventID int64
	Agreed        bool
	At            *time.Time
	Token         *model.MyAgreementToken
}

// Agree puts a person's mark on the answer that an ask holds, or takes it off. answerEvent is the
// event that recorded the answer.
func (a *Asks) Agree(ctx context.Context, askID string, answerEvent int64, agreed bool, who model.Actor) (Agreement, error) {
	if access.HidesID(ctx, askID) {
		return Agreement{}, apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	}
	tx, err := a.Server.Begin(ctx)
	if err != nil {
		return Agreement{}, err
	}
	defer tx.Rollback(ctx)
	facts, err := asks.FactsUnchecked(ctx, tx, askID)
	var marked asks.Marked
	if err == nil {
		marked, err = asks.HoldMarked(ctx, tx, facts.Owner(), askID, answerEvent)
	}
	switch {
	case errors.Is(err, asks.ErrNone):
		return Agreement{}, apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	case err != nil:
		return Agreement{}, err
	case !marked.Found:
		return Agreement{}, apicode.Refuse(apicode.AnswerNotFound,
			"event %d records no answer of ask %s: name the event_id GET /api/v1/me/answers carries on the answer's row", answerEvent, askID)
	case marked.OriginalAt == nil || !slices.Contains(marked.Current, answerEvent):
		return Agreement{}, apicode.Refuse(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", answerEvent, askID)
	}
	mark := asks.Agreement{Login: model.CanonicalLogin(who.ID), AskID: askID, AnswerEvents: marked.Current, AnsweredAt: *marked.OriginalAt}
	if act := who.Act; act != nil {
		mark.TokenID, mark.Session = named(act.TokenID), named(act.Session)
		mark.SessionProven = mark.Session != nil && act.SessionProven
	}
	agreement := Agreement{AnswerEventID: marked.Current[0], Agreed: agreed}
	if agreed {
		stored, err := asks.Agree(ctx, tx, mark)
		if err != nil {
			return Agreement{}, err
		}
		agreement.At, agreement.Token = &stored.At, stored.Token()
	} else {
		if agreement.At, err = asks.WithdrawAgreement(ctx, tx, mark); err != nil {
			return Agreement{}, err
		}
		agreement.Agreed = agreement.At != nil
	}
	return agreement, tx.Commit(ctx)
}

func named(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}
