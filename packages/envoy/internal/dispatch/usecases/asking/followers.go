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
	// Undo, where set, joins a change that takes back an earlier one to its record.
	Undo *Undo
}

// Undo is what the undo of an earlier change adds to its transaction: a check before the first
// write, and a record after the last one.
type Undo struct {
	Check, Keep func(ctx context.Context, tx store.Tx) error
}

var errFollowsAlready = errors.New("usecases: the session follows the ask already")

// Follow changes whether a session follows an ask. It returns the event of the change, or none
// where the session followed the ask already.
func (a *Asks) Follow(ctx context.Context, follow Follow, who model.Actor, read ReadBack) ([]model.Event, error) {
	readBack := func(ctx context.Context, tx store.Tx) error {
		if read == nil {
			return nil
		}
		return read(ctx, tx, follow.AskID)
	}
	var appended []*model.Event
	err := a.withoutDocuments(ctx, func(ctx context.Context, tx store.Tx) error {
		if err := readBack(ctx, tx); err != nil || follow.Undo == nil {
			return err
		}
		return follow.Undo.Keep(ctx, tx)
	}, func(tx store.Tx, writes *writequeue.Writes, unsent *asks.Unsent) error {
		lock, err := a.Server.HoldAsk(ctx, tx, follow.AskID, ToFollow)
		if err != nil {
			return err
		}
		if follow.Undo != nil {
			if err := follow.Undo.Check(ctx, tx); err != nil {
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
			return apicode.Refuse(apicode.FollowerNotFound, "session does not follow this ask")
		case follow.Undo != nil:
			return nil
		}
		if err := readBack(ctx, tx); err != nil {
			return err
		}
		return errFollowsAlready
	})
	if errors.Is(err, errFollowsAlready) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return stored(appended), nil
}

// HandTo asks another person an open ask.
func (a *Asks) HandTo(ctx context.Context, askID, login string, who model.Actor, read ReadBack) (Written, error) {
	var written Written
	var event *model.Event
	if err := a.withoutDocuments(ctx, read.of(&written.Ask.ID), func(tx store.Tx, writes *writequeue.Writes, unsent *asks.Unsent) error {
		lock, err := a.Server.HoldAsk(ctx, tx, askID, ToChange)
		if err != nil {
			return err
		}
		current, err := asks.Read(ctx, unsent, lock, askID)
		if err != nil {
			return err
		}
		if current.Ask.State != asks.StateOpen {
			return apicode.Refuse(apicode.AskNotOpen, "only open asks may be handed to another person")
		}
		handed, handedOn, err := asks.HandTo(ctx, unsent, lock, current.Ask.ID, login, who)
		if err != nil {
			return err
		}
		written.Ask = handed
		event, err = a.appendAskEvent(writes, handedOn)
		return err
	}); err != nil {
		return Written{}, err
	}
	written.Events = stored([]*model.Event{event})
	return written, nil
}
