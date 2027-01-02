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
	t.Run("groups", func(t *testing.T) {
		TestGroups(t, func(*testing.T) (roleservice.GroupRecords, func(roleservice.Groups)) {
			w := world()
			return w.Stores().Groups, w.Serve
		})
	})
	t.Run("presence", func(t *testing.T) {
		TestPresence(t, func(*testing.T) PresenceRig {
			w := world()
			return PresenceRig{Store: w.Stores().Presence, Seen: w.Seen, Takes: w.SeenTaking, Gone: w.Gone, Lose: w.LosePresence,
				Back: func(ago time.Duration) { w.WriterAway(ago < sessiontiming.LiveWindow) }}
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
	t.Run("holders", func(t *testing.T) {
		TestHolderMarks(t, func(*testing.T) roleservice.HolderMarks { return world().Stores().Holders })
	})
}
