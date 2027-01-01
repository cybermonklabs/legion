package rolestore_test

import (
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

func TestStoreContract(t *testing.T) {
	r := start(t)
	client := r.client(t, r.cluster.URL())
	open := func(t *testing.T, streams ...string) roleservice.Stores {
		r.empty(t, streams...)
		return r.open(t, client)
	}
	for stream, bucket := range map[string]func(roleservice.Stores) roleservice.Bucket{
		leasesStream:   func(s roleservice.Stores) roleservice.Bucket { return s.Leases },
		linksStream:    func(s roleservice.Stores) roleservice.Bucket { return s.Links },
		outcomesStream: func(s roleservice.Stores) roleservice.Bucket { return s.Outcomes },
	} {
		t.Run("bucket "+stream, func(t *testing.T) {
			empty := func(t *testing.T) roleservice.Bucket { return bucket(open(t, stream)) }
			storetest.TestBucket(t, empty)
			if stream != outcomesStream {
				storetest.TestDeletes(t, empty)
			}
		})
	}
	t.Run("a spoiled value", func(t *testing.T) { spoiledValues(t, r, client) })
	t.Run("groups", func(t *testing.T) {
		storetest.TestGroups(t, func(t *testing.T) (roleservice.GroupRecords, func(roleservice.Groups)) {
			return open(t, groupsStream, copyStream).Groups, func(g roleservice.Groups) { r.serve(t, g) }
		})
	})
	t.Run("presence", func(t *testing.T) {
		storetest.TestPresence(t, func(t *testing.T) storetest.PresenceRig {
			return storetest.PresenceRig{
				Store: open(t, presenceStream).Presence,
				Seen:  func(session, process string) { r.seen(t, session, process) },
				Takes: func(session, process string, modes ...string) { r.takes(t, session, process, modes...) },
				Gone:  func(session, process string) { r.drop(t, native.PresenceBucket, presenceKey(t, session, process)) },
				Lose:  func() { r.lose(t, presenceStream) },
			}
		})
	})
	t.Run("marks", func(t *testing.T) {
		marks := open(t).Marks
		mark, readErr := marks.Read(t.Context(), "ses_1")
		standing, listErr := marks.Standing(t.Context())
		if readErr != nil || listErr != nil || mark != (rolelease.Mark{Stands: rolelease.No}) || len(standing) > 0 {
			t.Errorf("the mark is read as %+v (%v), and %v stand (%v), want none", mark, readErr, standing, listErr)
		}
	})
	t.Run("projects", func(t *testing.T) {
		storetest.TestProjects(t, func(t *testing.T) (roleservice.Projects, func(string, rolelease.Answer)) {
			stores := open(t, projectsStream)
			rolestoretest.Private(t, r.conn)
			return stores.Projects, func(project string, public rolelease.Answer) {
				switch public {
				case rolelease.No:
					rolestoretest.Private(t, r.conn, project)
				case rolelease.Yes:
					rolestoretest.Private(t, r.conn)
				default:
					r.empty(t, projectsStream)
				}
			}
		})
	})
	t.Run("notices", func(t *testing.T) {
		storetest.TestNotices(t, func(t *testing.T) storetest.NoticeRig {
			stores := open(t, bus.Stream)
			var mu sync.Mutex
			var pushed []storetest.Notice
			sub, err := r.conn.Subscribe(storetest.PushSubject, func(m *nats.Msg) {
				mu.Lock()
				defer mu.Unlock()
				pushed = append(pushed, storetest.Notice{Subject: m.Subject, Body: m.Data})
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			r.cluster.AwaitInterest(t, storetest.PushSubject)
			return storetest.NoticeRig{Store: stores.Notices, Pushed: func() []storetest.Notice {
				mu.Lock()
				defer mu.Unlock()
				return pushed
			}, Stored: func() []storetest.Notice {
				messages, err := testnats.StoredMessages(r.js, bus.Stream)
				if err != nil {
					t.Fatal(err)
				}
				var stored []storetest.Notice
				for _, m := range messages {
					stored = append(stored, storetest.Notice{Subject: m.Subject, ID: m.Header.Get(nats.MsgIdHdr), Body: m.Data})
				}
				return stored
			}}
		})
	})
	t.Run("held", func(t *testing.T) {
		storetest.TestHeld(t, func(t *testing.T) storetest.HeldRig {
			stores := open(t, leasesStream)
			return storetest.HeldRig{Leases: stores.Leases, Held: stores.Held, Lose: func() { r.lose(t, leasesStream) }}
		})
	})
}

func (r *rig) serve(t *testing.T, groups roleservice.Groups) {
	t.Helper()
	if groups.Small.Side == roleservice.SideMissing {
		return
	}
	sides := map[roleservice.Side]roles.GroupSide{
		roleservice.SideListener: roles.GroupListener, roleservice.SideService: roles.GroupService, roleservice.SideMoving: roles.GroupMoving,
	}
	record := func(group roleservice.Group) roles.Group {
		said := roles.Group{Side: sides[group.Side], From: sides[group.From], LeasesLostAt: group.LeasesLostAt, RestoredAt: group.RestoredAt}
		if group.Side == roleservice.SideMoving {
			said.StartedAt = moved
		}
		return said
	}
	small := record(groups.Small)
	small.Roles = slices.Sorted(maps.Keys(groups.InSmall))
	rolestoretest.Serve(t, r.conn, small, record(groups.Rest))
}
