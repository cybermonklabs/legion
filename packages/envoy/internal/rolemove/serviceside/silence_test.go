package serviceside

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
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

// TestAComparisonThatIsCutOffKeepsWhatWasRead has a leader whose count and list differ, as they do while messages come.
func TestAComparisonThatIsCutOffKeepsWhatWasRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listed, asked := 2, []uint64{}
		mail := newShelf(atleader.Stream{Name: "S", Request: func(_ context.Context, message *nats.Msg) (*nats.Msg, error) {
			if strings.Contains(message.Subject, ".INFO.") {
				return &nats.Msg{Data: fmt.Appendf(nil, `{"total":1,"state":{"messages":1,"last_seq":7,"subjects":{"mail.a":%d}}}`, listed)}, nil
			}
			var question struct {
				Seq uint64 `json:"seq"`
			}
			if err := json.Unmarshal(message.Data, &question); err != nil {
				return nil, err
			}
			if asked = append(asked, question.Seq); question.Seq > 7 {
				return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}, nil
			}
			return &nats.Msg{Data: []byte(`{"message":{"subject":"mail.a","seq":7}}`)}, nil
		}}, "mail.", 1)
		reads := func(limit time.Duration) (first uint64, err error) {
			asked = nil
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			_, _, err = mail.catchUp(ctx, func() bool { return true })
			return asked[0], err
		}
		for _, row := range []struct {
			name   string
			limit  time.Duration
			listed int
			from   uint64
			fails  bool
		}{
			{"the first reading, which its time cuts off", 10 * time.Millisecond, 2, 1, true},
			{"the next one", 10 * time.Millisecond, 2, 8, true},
			{"one with time for each comparison", time.Minute, 2, 8, true},
			{"the one after it", time.Minute, 1, 1, false},
		} {
			listed = row.listed
			if from, err := reads(row.limit); from != row.from || (err != nil) != row.fails {
				t.Errorf("%s begins at message %d and ends with %v, want it to begin at %d and to fail: %t", row.name, from, err, row.from, row.fails)
			}
		}
	})
}
