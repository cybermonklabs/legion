package asking

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Follow says whether a session is to follow an ask.
type Follow struct {
	AskID, Session string
	Follows        bool
}

// Undo is what the undo of an earlier change of a follower adds to its transaction: a check before
// the first write, and a record after the last one.
type Undo struct {
	Check, Keep func(ctx context.Context, tx store.Tx, follow Follow) error
}

type undoKey struct{}

// WithUndo makes a change of a follower that ctx makes the undo of an earlier one.
func WithUndo(ctx context.Context, undo Undo) context.Context {
	return context.WithValue(ctx, undoKey{}, undo)
}

var errFollowsAlready = errors.New("usecases: the session follows the ask already")

// Follow changes whether a session follows an ask. It returns the event of the change, or none
// where the session followed the ask already.
func (a *Asks) Follow(ctx context.Context, follow Follow, who model.Actor, last LastStep) ([]model.Event, time.Time, error) {
	undo, undoes := ctx.Value(undoKey{}).(Undo)
	var appended []*model.Event
	end := a.ending(last, func() Written { return Written{Ask: asks.Ask{ID: follow.AskID}, Events: stored(appended)} })
	var lock store.OwnerLock
	committed, err := a.withoutDocuments(ctx, a.holding(follow.AskID, ToFollow, &lock), func(ctx context.Context, tx store.Tx, ofDocuments []model.Event) error {
		if undoes {
			if err := undo.Keep(ctx, tx, follow); err != nil {
				return err
			}
		}
		if end == nil {
			return nil
		}
		return end(ctx, tx, ofDocuments)
	}, func(tx store.Tx, writes *writequeue.Writes, unsent *asks.Unsent) error {
		if undoes {
			if err := undo.Check(ctx, tx, follow); err != nil {
				return err
			}
		}
		change := asks.Follow
		if !follow.Follows {
			change = asks.Unfollow
		}
		following, err := change(ctx, unsent, lock, follow.AskID, follow.Session, who, time.Now().UTC())
		switch {
		case err != nil:
			return err
		case following.Changed:
			event, err := a.appendAskEvent(writes, following.Event())
			appended = append(appended, event)
			return err
		case !follow.Follows:
			return RefuseUnfollowing(false)
		case undoes:
			return nil
		}
		if end != nil {
			if err := end(ctx, tx, nil); err != nil {
				return err
			}
		}
		return errFollowsAlready
	})
	if errors.Is(err, errFollowsAlready) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	return stored(appended), committed, nil
}

// RefuseUnfollowing refuses to end the follow of a session that does not follow the ask.
func RefuseUnfollowing(follows bool) error {
	if follows {
		return nil
	}
	return apicode.Refuse(apicode.FollowerNotFound, "session does not follow this ask")
}

// HandTo asks another person an open ask.
func (a *Asks) HandTo(ctx context.Context, askID, login string, who model.Actor, last LastStep) (Written, error) {
	var ask asks.Ask
	var event *model.Event
	written := func() Written { return Written{Ask: ask, Events: stored([]*model.Event{event})} }
	var lock store.OwnerLock
	committed, err := a.withoutDocuments(ctx, a.holding(askID, ToHandOn, &lock), a.ending(last, written), func(_ store.Tx, writes *writequeue.Writes, unsent *asks.Unsent) error {
		current, err := asks.Locked(ctx, unsent, lock, askID)
		if err != nil {
			return err
		}
		if err := RefuseHandingOn(current.Ask); err != nil {
			return err
		}
		var handedOn *asks.Event
		ask, handedOn, err = asks.HandTo(ctx, unsent, lock, current.Ask.ID, login, who)
		if err != nil {
			return err
		}
		event, err = a.appendAskEvent(writes, handedOn)
		return err
	})
	if err != nil {
		return Written{}, err
	}
	handed := written()
	handed.CommittedAt = committed
	return handed, nil
}

// RefuseHandingOn refuses to hand the stored ask to another person once it ended.
func RefuseHandingOn(ask asks.Ask) error {
	if ask.State != asks.StateOpen {
		return apicode.Refuse(apicode.AskNotOpen, "only open asks may be handed to another person")
	}
	return nil
}
