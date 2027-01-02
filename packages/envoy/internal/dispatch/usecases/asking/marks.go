package asking

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SnoozeIn puts an ask off for a person until a time, or no longer where until is nil, in the
// transaction of a larger change. It returns the event for that change to append, or nil where
// nothing changed.
func (a *Asks) SnoozeIn(ctx context.Context, tx store.Tx, askID string, until *time.Time, who model.Actor) (*model.Event, error) {
	target, err := asks.SnoozeTargetUnchecked(ctx, tx, askID, until)
	switch {
	case err != nil:
		return nil, err
	case until != nil && !target.Future:
		return nil, apicode.Refuse(apicode.SnoozeInput, "snoozed_until must be in the future")
	case until != nil && target.Project == nil:
		return nil, apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	case target.Project == nil || target.Stands == nil:
		return nil, nil
	}
	project, login := *target.Project, model.CanonicalLogin(who.ID)
	lock, err := store.HoldOwner(ctx, tx, store.ProjectOwner(project))
	if err != nil {
		return nil, err
	}
	var changed bool
	if until == nil {
		changed, err = marks.Unsnooze(ctx, tx, lock, project, login, askID)
	} else {
		var stored time.Time
		var previous *time.Time
		stored, previous, err = marks.Snooze(ctx, tx, lock, project, login, askID, *target.Stands, *until)
		changed = previous == nil || !previous.Equal(stored)
	}
	if errors.Is(err, asks.ErrNone) {
		err = apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil || !changed {
		return nil, err
	}
	event := model.UserStateUpdated.New(model.Event{ProjectKey: &project}, who,
		model.UserStateEventPayload{Login: login, Changed: []string{"snoozed"}})
	return &event, nil
}

// Agreement is what a person's mark on an answer came to.
type Agreement struct {
	Agreed bool
	At     *time.Time
	Token  *model.MyAgreementToken
}

// Agree puts a person's mark on the answer that an ask holds, or takes it off. answerEvent is the
// event that recorded the answer.
func (a *Asks) Agree(ctx context.Context, askID string, answerEvent int64, agreed bool, who model.Actor) (Agreement, error) {
	var marked asks.Marked
	tx, err := a.Server.BeginInTurn(ctx, func(ctx context.Context, tx store.Tx) error {
		facts, err := asks.FactsUnchecked(ctx, tx, askID)
		if err != nil {
			return err
		}
		marked, err = asks.HoldMarked(ctx, tx, facts.Owner(), askID, answerEvent)
		return err
	})
	if errors.Is(err, asks.ErrNone) {
		return Agreement{}, apicode.Refuse(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil {
		return Agreement{}, err
	}
	defer tx.Rollback(ctx)
	switch {
	case marked.Answer == nil:
		return Agreement{}, apicode.Refuse(apicode.AnswerNotFound,
			"event %d records no answer of ask %s: name the event_id GET /api/v1/me/answers carries on the answer's row", answerEvent, askID)
	case !asks.AnswerStands(marked.Ask, marked.Answer.At):
		return Agreement{}, apicode.Refuse(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", answerEvent, askID)
	}
	login, maker := model.CanonicalLogin(who.ID), agreements.MakerOf(who)
	answer := agreements.Answer{AskID: askID, EventID: answerEvent, At: marked.At}
	agreement := Agreement{Agreed: agreed}
	if agreed {
		stored, _, err := agreements.Agree(ctx, tx, login, answer, maker)
		if err != nil {
			return Agreement{}, err
		}
		tokenName := ""
		if stored.TokenID != nil {
			tokenName = who.Act.TokenName
		}
		agreement.At, agreement.Token = &stored.At, asks.ThroughToken(agreements.Maker{TokenID: stored.TokenID, Session: stored.Session}, tokenName)
	} else {
		if _, agreement.At, err = agreements.TakeBack(ctx, tx, login, answer, maker); err != nil {
			return Agreement{}, err
		}
		agreement.Agreed = agreement.At != nil
	}
	return agreement, tx.Commit(ctx)
}
