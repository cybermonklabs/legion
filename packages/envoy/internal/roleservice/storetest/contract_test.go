package storetest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

func TestStoreContract(t *testing.T) {
	world := func() *World { return NewWorldOn(time.Now) }
	t.Run("bucket", func(t *testing.T) {
		TestBucket(t, func(*testing.T) roleservice.Bucket { return new(Bucket) })
	})
	t.Run("groups", func(t *testing.T) {
		TestGroups(t, func(*testing.T) (roleservice.GroupRecords, func(roleservice.Groups)) {
			w := world()
			return w.Stores().Groups, w.Serve
		})
	})
	t.Run("presence", func(t *testing.T) {
		TestPresence(t, func(*testing.T) PresenceRig {
			w := world()
			return PresenceRig{Store: w.Stores().Presence, Seen: w.Seen, Gone: w.Gone, Lose: w.LosePresence}
		})
	})
	t.Run("marks", func(t *testing.T) {
		TestMarks(t, func(*testing.T) (roleservice.Marks, func(string, rolelease.Mark)) {
			w := world()
			return w.Stores().Marks, w.Mark
		})
	})
	t.Run("projects", func(t *testing.T) {
		TestProjects(t, func(*testing.T) (roleservice.Projects, func(string, rolelease.Answer)) {
			w := world()
			return w.Stores().Projects, w.Private
		})
	})
	t.Run("notices", func(t *testing.T) {
		TestNotices(t, func(*testing.T) NoticeRig {
			w := world()
			return NoticeRig{Store: w.Stores().Notices, Stored: w.Notices, Pushed: w.Pushes}
		})
	})
	t.Run("held", func(t *testing.T) {
		TestHeld(t, func(*testing.T) HeldRig {
			w := world()
			return HeldRig{Leases: &w.Leases, Held: w.Stores().Held, Lose: w.Leases.Lose}
		})
	})
}
