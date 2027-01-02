package listenerside

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

func TestAWayBackComesToAnEndForEachKindOfSender(t *testing.T) {
	for _, from := range sendersToTheService {
		t.Run(from.name, func(t *testing.T) {
			f := start(t)
			now := time.Now()
			clock := func() time.Time { return now }
			world := rolemovetest.New(clock)
			world.Group = bus.RoleGroupSmall
			for store := range 2 {
				world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupService, Number: 5, Roles: []string{reviewer.Key()}})
			}
			waiting := from.take(t, "publish.a")
			if sent := world.Service.Send(waiting, 0); sent.State != rolemove.WriteDone {
				t.Fatalf("the message does not wait at the service: %+v", sent)
			}
			mover := world.Mover(rolelease.SideListener)
			mover.Listener = f.side

			copies, void := map[rolemove.Step]int{}, 0
			var last rolemove.Decision
			for range 3000 {
				last = mover.Decide(t.Context(), clock)
				now = now.Add(50 * time.Millisecond)
				if last.Until.After(now) {
					now = last.Until
				}
				if last.End != "" {
					break
				}
				for _, a := range last.Actions {
					switch a.Kind {
					case rolemove.ActionCopy:
						copies[last.State.Step]++
					case rolemove.ActionNote:
						void = max(void, len(a.Note.Record.Place.Void))
					}
				}
				if len(last.Actions) > 0 {
					mover.Act(t.Context())
				}
			}
			if last.End != rolemove.EndDone {
				t.Errorf("the mover ends with %q (%s) after %d stops, want %q", last.End, last.Cause, last.State.Stops, rolemove.EndDone)
			}
			if total := copies[rolemove.StepAhead] + copies[rolemove.StepRest]; total != 1 {
				t.Errorf("the one message is copied %d times while the service serves and %d times in the stops, want once", copies[rolemove.StepAhead], copies[rolemove.StepRest])
			}
			note := world.Notes.Group(bus.RoleGroupSmall)
			if note.Side != roles.GroupListener || void != 0 {
				t.Errorf("the group is at %q and its records name %d void copies, want the listeners and none", note.Side, void)
			}
			read := f.side.Read(t.Context(), rolemove.ReadRequest{Small: note.Roles, Place: note.Place})
			for _, m := range read.Messages {
				if got, want := rolelease.CopyID(m.Record.From, m.ID, m.Role), rolelease.CopyID(waiting.Record.From, waiting.ID, waiting.Role); got != want {
					t.Logf("the log names the sender %s, and the service %s", named(m.Record.From), named(waiting.Record.From))
					break
				}
			}
			if len(read.Messages) != 1 {
				t.Errorf("%d messages are unread in the log, want the one that was carried", len(read.Messages))
			}
		})
	}
}

func named(from rolelease.Sender) string {
	return fmt.Sprintf("{kind %q, principal %q, session %q}", from.Kind, from.Principal, from.Session)
}
