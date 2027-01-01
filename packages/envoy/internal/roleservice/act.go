package roleservice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// ClockLimit is how far apart two clocks may be.
const ClockLimit = 10 * time.Second

// ActLimit is how long after a read of the groups' records an act that goes by it can still write.
const ActLimit = 30 * time.Second

const groupsAge = 10 * time.Second

// ErrListenerServes says that a listener serves the role. The program passes a send and a read of the
// holder on to one.
var ErrListenerServes = errors.New("a listener serves the role")

var (
	errMoving = errors.New("nobody serves the role now")
	errClock  = errors.New("the clocks of this replica and of the store are too far apart")
)

type groups struct {
	records GroupRecords
	now     func() time.Time
	turn    chan struct{}

	last    Groups
	readAt  time.Time
	clockOK bool
}

func newGroups(records GroupRecords, now func() time.Time) *groups {
	return &groups{records: records, now: now, turn: make(chan struct{}, 1)}
}

func (g *groups) read(ctx context.Context) (answer Groups, asked time.Time, clockOK bool, err error) {
	select {
	case g.turn <- struct{}{}:
		defer func() { <-g.turn }()
	case <-ctx.Done():
		return Groups{}, time.Time{}, false, context.Cause(ctx)
	}
	before := g.now()
	if age := before.Sub(g.readAt); !g.readAt.IsZero() && age >= 0 && age < groupsAge {
		return g.last, g.readAt, g.clockOK, nil
	}
	answer, err = g.records.Read(ctx)
	if err != nil {
		return Groups{}, time.Time{}, false, fmt.Errorf("read who serves the roles: %w", err)
	}
	after := g.now()
	g.last, g.readAt = answer, before
	g.clockOK = !answer.StoreTime.Before(before.Add(-ClockLimit)) && !answer.StoreTime.After(after.Add(ClockLimit))
	return g.last, g.readAt, g.clockOK, nil
}

// Of is the group of a role.
func (g Groups) Of(role rolelease.Role) Group {
	if g.InSmall[role.Key()] {
		return g.Small
	}
	return g.Rest
}

func (e *Engine) begin(ctx context.Context, role rolelease.Role, usesTime bool) (context.Context, context.CancelFunc, Group, error) {
	ctx, cancel := context.WithTimeout(ctx, ActLimit)
	answer, asked, clockOK, err := e.groups.read(ctx)
	group := answer.Of(role)
	switch {
	case err != nil:
	case group.Side == SideListener:
		err = ErrListenerServes
	case group.Side != SideService:
		err = errMoving
	case usesTime && !clockOK:
		err = errClock
	}
	if err != nil {
		cancel()
		return nil, nil, Group{}, err
	}
	act, end := context.WithTimeout(ctx, ActLimit-e.now().Sub(asked))
	return act, func() { end(); cancel() }, group, nil
}
