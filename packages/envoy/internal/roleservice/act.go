package roleservice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

// ActLimit is how long after a read of the groups' records an act that goes by it can still write.
const ActLimit = 30 * time.Second

// ClockLimit is how far apart two clocks may be.
const ClockLimit = 10 * time.Second

const answerAge = 10 * time.Second

// StopWait is how long a call waits for the end of a stop. Its caller waits five seconds, and the call needs some of
// them for the answer.
const StopWait = 4 * time.Second

const notePace = 200 * time.Millisecond

// ErrListenerServes says that a listener serves the role. The program passes a send and a read of the
// holder on to one.
var ErrListenerServes = errors.New("a listener serves the role")

var (
	errMoving = errors.New("nobody serves the role now")
	errClock  = errors.New("the clocks of this replica and of a store are too far apart")
)

// A stop ends within seconds, and a group without a record stays without one until somebody writes it. So a call waits
// for the first alone.
type stopped struct{ group contracts.CutoffGroup }

func (stopped) Error() string { return errMoving.Error() }

func (stopped) Unwrap() error { return errMoving }

type kept[T any] struct {
	ask       func(ctx context.Context) (T, error)
	storeTime func(answer T) time.Time
	now       func() time.Time
	turn      chan struct{}

	asks atomic.Uint64
	last atomic.Pointer[keptAnswer[T]]

	mu     sync.Mutex
	next   *asking[T]
	asking bool
}

type keptAnswer[T any] struct {
	answer  T
	askedAt time.Time
	clockOK bool
	nth     uint64
}

type asking[T any] struct {
	done   chan struct{}
	answer T
	err    error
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
	return k.younger(ctx, answerAge)
}

func (k *kept[T]) younger(ctx context.Context, limit time.Duration) (answer T, asked time.Time, clockOK bool, err error) {
	select {
	case k.turn <- struct{}{}:
		defer func() { <-k.turn }()
	case <-ctx.Done():
		return answer, time.Time{}, false, context.Cause(ctx)
	}
	said := k.last.Load()
	if said != nil {
		if age := k.now().Sub(said.askedAt); age >= 0 && age < limit {
			return said.answer, said.askedAt, said.clockOK, nil
		}
	}
	if said, err = k.askNow(ctx); err != nil {
		return answer, time.Time{}, false, err
	}
	return said.answer, said.askedAt, said.clockOK, nil
}

func (k *kept[T]) askNow(ctx context.Context) (*keptAnswer[T], error) {
	said := &keptAnswer[T]{nth: k.asks.Add(1), askedAt: k.now()}
	var err error
	if said.answer, err = k.ask(ctx); err != nil {
		return nil, err
	}
	said.clockOK = ClockAgrees(k.storeTime(said.answer), said.askedAt, k.now())
	for {
		last := k.last.Load()
		if last != nil && last.nth > said.nth || k.last.CompareAndSwap(last, said) {
			return said, nil
		}
	}
}

func (k *kept[T]) atLeader(ctx context.Context) (T, error) {
	k.mu.Lock()
	if k.next == nil {
		k.next = &asking[T]{done: make(chan struct{})}
	}
	next := k.next
	if !k.asking {
		k.asking = true
		go k.answerAll(context.WithoutCancel(ctx))
	}
	k.mu.Unlock()
	select {
	case <-next.done:
		return next.answer, next.err
	case <-ctx.Done():
		var none T
		return none, context.Cause(ctx)
	}
}

func (k *kept[T]) answerAll(ctx context.Context) {
	for {
		k.mu.Lock()
		now := k.next
		k.next, k.asking = nil, now != nil
		k.mu.Unlock()
		if now == nil {
			return
		}
		limited, cancel := context.WithTimeout(ctx, answerAge)
		said, err := k.askNow(limited)
		cancel()
		if now.err = err; err == nil {
			now.answer = said.answer
		}
		close(now.done)
	}
}

// ClockAgrees says whether the time of a store that was asked between before and after differs from those by no
// more than the ten seconds that the rules of a lease allow for.
func ClockAgrees(store, before, after time.Time) bool {
	return !store.Before(before.Add(-ClockLimit)) && !store.After(after.Add(ClockLimit))
}

// Of is the group of a role.
func (g Groups) Of(role rolelease.Role) Group {
	if g.InSmall[role.Key()] {
		return g.named(contracts.CutoffSmall)
	}
	return g.named(contracts.CutoffRest)
}

func (g Groups) named(name contracts.CutoffGroup) Group {
	group := g.Rest
	if name == contracts.CutoffSmall {
		group = g.Small
	}
	group.name = name
	return group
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
	case group.Side == SideMoving:
		err = stopped{group.name}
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

// afterStop does an act, and does it again once a stop that it met is over. The second try finds what the first one
// wrote, like the try of a caller that asks again.
func afterStop[T any](ctx context.Context, e *Engine, act func() (T, error)) (T, error) {
	waits, end := context.WithTimeout(ctx, e.stopWait)
	defer end()
	for {
		answer, err := act()
		stop, met := errors.AsType[stopped](err)
		if !met || !e.stopEnds(waits, stop.group) {
			return answer, err
		}
	}
}

func (e *Engine) stopEnds(ctx context.Context, group contracts.CutoffGroup) bool {
	for ctx.Err() == nil {
		if groups, _, _, err := e.groups.younger(ctx, notePace); err == nil && groups.named(group).Side != SideMoving {
			return true
		}
		select {
		case <-ctx.Done():
		case <-time.After(notePace):
		}
	}
	return false
}
