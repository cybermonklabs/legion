package roleservice_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// The clock of the records' store is ahead of the engine's, and the hour is over by the store's.
func TestTheStartTimeOfADeadMoveIsTakenOutAfterAnHour(t *testing.T) {
	const ahead = 5 * time.Second
	synctest.Test(t, func(t *testing.T) {
		s := stopScene(t, nil, asItIs)
		s.world.StoreBehind(-ahead)
		defer s.runs()()
		dead := roleservice.Group{Side: roleservice.SideService, Goal: roleservice.SideListener, Number: served + 1, StartedAt: s.world.Now()}
		opened := dead
		opened.Goal = opened.Side
		s.world.Serve(roleservice.Groups{Small: opened, Rest: dead})
		stands := func(when string, want roleservice.Group) {
			t.Helper()
			groups, err := s.world.Stores().Groups.Read(t.Context())
			if err != nil || groups.Rest != want || groups.Small != opened {
				t.Fatalf("%s the records are %+v and %+v (%v), want %+v and %+v", when, groups.Small, groups.Rest, err, opened, want)
			}
		}
		time.Sleep(time.Hour - ahead - time.Second)
		stands("before the hour is over,", dead)
		time.Sleep(2 * time.Second)
		stands("after the hour,", roleservice.Group{Side: roleservice.SideService, Number: served + 2})
	})
}
