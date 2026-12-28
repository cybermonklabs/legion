package roleservice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

const (
	// actLimit is how long an act may run after the read that says who serves the role. A move of a
	// group waits longer than this before the other side serves.
	actLimit = 30 * time.Second
	// groupsAge is how long that read counts.
	groupsAge = 10 * time.Second
	// clockLimit is how far this clock and the store's may be apart.
	clockLimit = 10 * time.Second
)

// ErrListenerServes says that a listener serves the role. The program passes a send and a read of the
// holder on to one.
var ErrListenerServes = errors.New("a listener serves the role")

var (
	errMoving = errors.New("nobody serves the role now")
	errClock  = errors.New("the clocks of this replica and of the store are too far apart")
)

// groups keeps the last answer about who serves the roles.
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

// read gives an answer that is at most groupsAge old, when it was asked for, and whether the two clocks
// agreed then.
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
	g.clockOK = !answer.StoreTime.Before(before.Add(-clockLimit)) && !answer.StoreTime.After(after.Add(clockLimit))
	return g.last, g.readAt, g.clockOK, nil
}

// Of is the group of a role.
func (g Groups) Of(role rolelease.Role) Group {
	if g.InSmall[role.Key()] {
		return g.Small
	}
	return g.Rest
}

// begin starts an act on a role that this service serves. The act has to end with the returned context,
// since another side may serve the role after that. usesTime is an act whose decision or record rests
// on the clock.
func (e *Engine) begin(ctx context.Context, role rolelease.Role, usesTime bool) (context.Context, context.CancelFunc, Group, error) {
	ctx, cancel := context.WithTimeout(ctx, actLimit)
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
	act, end := context.WithTimeout(ctx, actLimit-e.now().Sub(asked))
	return act, func() { end(); cancel() }, group, nil
}
