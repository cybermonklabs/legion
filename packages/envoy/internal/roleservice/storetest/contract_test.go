package storetest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/sessiontiming"
)

func TestStoreContract(t *testing.T) {
	world := func() *World { return NewWorldOn(time.Now) }
	t.Run("bucket", func(t *testing.T) {
		open := func(*testing.T) roleservice.Bucket { return &world().Leases }
		TestBucket(t, open)
		TestDeletes(t, open)
	})
	t.Run("the links say which store they are", func(t *testing.T) {
		w := world()
		TestIdentity(t, func(*testing.T) roleservice.LinkStore { return w.Stores().Links }, func(*testing.T) { w.Links.Lose() })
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
			return PresenceRig{Store: w.Stores().Presence, Seen: w.Seen, Gone: w.Gone, Lose: w.LosePresence,
				ListenersBack:   func(ago time.Duration) { w.WriterAway(ago < sessiontiming.LiveWindow) },
				ReadServiceBack: func(ago time.Duration) { w.ReadServiceAway(ago < sessiontiming.LiveWindow) }}
		})
	})
	t.Run("marks", func(t *testing.T) {
		TestMarks(t, func(*testing.T) MarkRig {
			w := world()
			return MarkRig{Store: w.Stores().Marks, Set: w.Mark, Drop: w.DropMark,
				Lose: func() { w.LoseMarks(MarkOwner) }, Complete: func() { w.CompleteMarks(MarkOwner) }, Leave: func() { w.Leave(MarkOwner) }}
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
