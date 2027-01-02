package roleservice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// ActLimit is how long after a read of the groups' records an act that goes by it can still write.
const ActLimit = 30 * time.Second

// ClockLimit is how far apart two clocks may be.
const ClockLimit = 10 * time.Second

const answerAge = 10 * time.Second

// ErrListenerServes says that a listener serves the role. The program passes a send and a read of the
// holder on to one.
var ErrListenerServes = errors.New("a listener serves the role")

var (
	errMoving = errors.New("nobody serves the role now")
	errClock  = errors.New("the clocks of this replica and of a store are too far apart")
)

type kept[T any] struct {
	ask       func(ctx context.Context) (T, error)
	storeTime func(answer T) time.Time
	now       func() time.Time
	turn      chan struct{}

	last    T
	askedAt time.Time
	clockOK bool
}

func keptGroups(stores Stores, now func() time.Time) *kept[Groups] {
	return &kept[Groups]{
		ask: func(ctx context.Context) (Groups, error) {
			groups, err := stores.Groups.Read(ctx)
			if err != nil {
				return Groups{}, fmt.Errorf("read who serves the roles: %w", err)
			}
			return groups, nil
		},
		storeTime: func(groups Groups) time.Time { return groups.StoreTime }, now: now, turn: make(chan struct{}, 1),
	}
}

func keptTime(ask func(ctx context.Context) (time.Time, error), now func() time.Time) *kept[time.Time] {
	if ask == nil {
		return nil
	}
	return &kept[time.Time]{
		ask: ask, storeTime: func(answer time.Time) time.Time { return answer }, now: now, turn: make(chan struct{}, 1),
	}
}

func (k *kept[T]) read(ctx context.Context) (answer T, asked time.Time, clockOK bool, err error) {
	select {
	case k.turn <- struct{}{}:
		defer func() { <-k.turn }()
	case <-ctx.Done():
		return answer, time.Time{}, false, context.Cause(ctx)
	}
	before := k.now()
	if age := before.Sub(k.askedAt); !k.askedAt.IsZero() && age >= 0 && age < answerAge {
		return k.last, k.askedAt, k.clockOK, nil
	}
	if answer, err = k.ask(ctx); err != nil {
		return answer, time.Time{}, false, err
	}
	after := k.now()
	k.last, k.askedAt = answer, before
	k.clockOK = ClockAgrees(k.storeTime(answer), before, after)
	return k.last, k.askedAt, k.clockOK, nil
}

// ClockAgrees says whether the time of a store that was asked between before and after differs from those by no
// more than the ten seconds that the rules of a lease allow for.
func ClockAgrees(store, before, after time.Time) bool {
	return !store.Before(before.Add(-ClockLimit)) && !store.After(after.Add(ClockLimit))
}

// Of is the group of a role.
func (g Groups) Of(role rolelease.Role) Group {
	if g.InSmall[role.Key()] {
		return g.Small
	}
	return g.Rest
}

func (e *Engine) begin(ctx context.Context, role rolelease.Role, usesTime bool) (context.Context, context.CancelFunc, Group, error) {
	return e.beginOn(ctx, role, usesTime, SideService)
}

func (e *Engine) beginOn(ctx context.Context, role rolelease.Role, usesTime bool, sides ...Side) (context.Context, context.CancelFunc, Group, error) {
	ctx, cancel := context.WithTimeout(ctx, ActLimit)
	answer, asked, clockOK, err := e.groups.read(ctx)
	group := answer.Of(role)
	switch {
	case err != nil:
	case slices.Contains(sides, group.Side):
		if usesTime && clockOK && e.clock != nil {
			_, _, clockOK, err = e.clock.read(ctx)
		}
		if err == nil && usesTime && !clockOK {
			err = errClock
		}
	case group.Side == SideListener:
		err = ErrListenerServes
	default:
		err = errMoving
	}
	if err != nil {
		cancel()
		return nil, nil, Group{}, err
	}
	act, end := context.WithTimeout(ctx, ActLimit-e.now().Sub(asked))
	return act, func() { end(); cancel() }, group, nil
}
