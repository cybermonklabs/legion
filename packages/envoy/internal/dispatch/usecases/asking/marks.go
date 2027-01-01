package asking

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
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
	case target.Project == nil:
		return nil, nil
	}
	project, login := *target.Project, model.CanonicalLogin(who.ID)
	lock, err := store.HoldOwner(ctx, tx, store.ProjectOwner(project))
	if err != nil {
		return nil, err
	}
	var changed bool
	if until == nil {
		changed, err = asks.Unsnooze(ctx, tx, lock, project, login, askID)
	} else {
		var stored time.Time
		var previous *time.Time
		stored, previous, err = asks.Snooze(ctx, tx, lock, project, login, askID, *until)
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

// Agreement is what a person's mark on an answer came to. Changed is false where the mark was so
// already, and where Kept says that an agent would take off or replace the mark that the person made.
type Agreement struct {
	Agreed  bool
	Changed bool
	Kept    bool
	At      *time.Time
	Token   *model.MyAgreementToken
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
	if marked.Answer == nil {
		return Agreement{}, apicode.Refuse(apicode.AnswerNotFound,
			"event %d records no answer of ask %s: name the event_id GET /api/v1/me/answers carries on the answer's row", answerEvent, askID)
	}
	if !asks.AnswerStands(marked.Ask, marked.Answer.At) {
		return Agreement{}, apicode.Refuse(apicode.AnswerNotCurrent,
			"the answer event %d records is no longer the answer of ask %s: a mark endorses the answer the ask holds now", answerEvent, askID)
	}
	agreement, err := agree(ctx, tx, asks.Agreement{AskID: askID, AnswerEvent: answerEvent, AnsweredAt: marked.At}, agreed, who)
	if err != nil {
		return Agreement{}, err
	}
	return agreement, tx.Commit(ctx)
}

// AgreeIn is Agree in the transaction of the caller, which holds the owner of the ask. It fails with
// asks.ErrNone where the ask or its answer is gone, and its refusal names the answer as the caller did.
func (a *Asks) AgreeIn(ctx context.Context, tx store.Tx, answer asks.NamedAnswer, agreed bool, who model.Actor) (Agreement, error) {
	marked, err := asks.ReadMarked(ctx, tx, answer.AskID, answer.Event)
	switch {
	case err != nil:
		return Agreement{}, err
	case marked.Answer == nil:
		return Agreement{}, asks.ErrNone
	case !asks.AnswerStands(marked.Ask, marked.Answer.At):
		return Agreement{}, apicode.Refuse(apicode.AnswerNotCurrent,
			"%d is no longer the answer that its ask holds: agree with the answer that the ask holds now", answer.Named)
	}
	return agree(ctx, tx, asks.Agreement{AskID: answer.AskID, AnswerEvent: answer.Event, AnsweredAt: marked.At}, agreed, who)
}

func agree(ctx context.Context, tx store.Tx, mark asks.Agreement, agreed bool, who model.Actor) (Agreement, error) {
	mark.Login = model.CanonicalLogin(who.ID)
	if act := who.Act; act != nil {
		mark.TokenID, mark.TokenName, mark.Session = named(act.TokenID), named(act.TokenName), named(act.Session)
	}
	agreement := Agreement{Agreed: agreed}
	if agreed {
		stored, err := asks.Agree(ctx, tx, mark)
		if err != nil {
			return Agreement{}, err
		}
		agreement.At, agreement.Token, agreement.Changed = &stored.At, stored.Token(), stored.Changed
		agreement.Kept = !stored.Changed && agreement.Token == nil && (mark.TokenID != nil || mark.Session != nil)
		return agreement, nil
	}
	var err error
	if agreement.At, agreement.Changed, err = asks.WithdrawAgreement(ctx, tx, mark); err != nil {
		return Agreement{}, err
	}
	agreement.Agreed, agreement.Kept = agreement.At != nil, agreement.At != nil
	return agreement, nil
}

func named(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}
