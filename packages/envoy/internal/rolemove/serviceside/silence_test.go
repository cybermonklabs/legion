package serviceside

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// TestTheOldSideGoesOnWhereALeaderSaysNothing has the leader of the leases fall silent as soon as the group is stopped.
func TestTheOldSideGoesOnWhereALeaderSaysNothing(t *testing.T) {
	f := start(t)
	world := rolemovetest.New(time.Now)
	world.Group = bus.RoleGroupSmall
	for store := range 2 {
		world.Notes.Put(store, world.Group, roles.Group{Side: roles.GroupListener, Number: 2, Roles: []string{reviewer.Key()}})
	}
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if message.Subject == "$JS.API.STREAM.INFO.KV_"+bus.RoleLeasesBucket && world.Notes.Group(world.Group).Side == roles.GroupMoving {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return ask(ctx, message)
	}
	f.fault.Store(&fault)
	ctx, end := context.WithTimeout(f.Context(), 45*time.Second)
	defer end()
	mover := world.Mover(rolelease.SideService)
	mover.Service = f.side
	var stopped time.Time
	var took time.Duration
	mover.Report = func(d rolemove.Decision) {
		switch side := d.State.Own.Side; {
		case side == roles.GroupMoving && stopped.IsZero():
			stopped = time.Now()
		case side == roles.GroupListener && !stopped.IsZero():
			took = time.Since(stopped)
			end()
		}
	}
	last, _ := mover.Run(ctx)
	if g := world.Notes.Group(world.Group); g.Side != roles.GroupListener || took == 0 || took > 15*time.Second {
		t.Errorf("%s after the stop the group is at %q: %s", took, g.Side, last.Cause)
	}
}
