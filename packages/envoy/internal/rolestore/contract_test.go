package rolestore_test

import (
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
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
			storetest.TestBucket(t, func(t *testing.T) roleservice.Bucket { return bucket(open(t, stream)) })
		})
	}
	t.Run("groups", func(t *testing.T) {
		storetest.TestGroups(t, func(t *testing.T) (roleservice.GroupRecords, func(roleservice.Groups)) {
			return open(t, claimsStream).Groups, func(g roleservice.Groups) { r.serve(t, g) }
		})
	})
	t.Run("presence", func(t *testing.T) {
		storetest.TestPresence(t, func(t *testing.T) storetest.PresenceRig {
			return storetest.PresenceRig{
				Store: open(t, presenceStream).Presence,
				Seen:  func(session, process string) { r.seen(t, session, process) },
				Gone:  func(session, process string) { r.drop(t, native.PresenceBucket, presenceKey(t, session, process)) },
				Lose:  func() { r.lose(t, presenceStream) },
			}
		})
	})
	t.Run("marks", func(t *testing.T) {
		storetest.TestMarks(t, func(t *testing.T) (roleservice.Marks, func(string, rolelease.Mark)) {
			stores := open(t, marksStream, fanoutStream)
			r.reconciled(t, 0)
			return stores.Marks, func(session string, mark rolelease.Mark) { r.mark(t, session, mark) }
		})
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

// serve writes the records that say this. Groups without a side have none.
func (r *rig) serve(t *testing.T, groups roleservice.Groups) {
	t.Helper()
	if groups.Small.Side == roleservice.SideMissing {
		return
	}
	record := func(group roleservice.Group) roles.Group {
		said := roles.Group{LeasesLostAt: group.LeasesLostAt, RestoredAt: group.RestoredAt}
		switch group.Side {
		case roleservice.SideListener:
			said.Side = roles.GroupListener
		case roleservice.SideService:
			said.Side = roles.GroupService
		default:
			said.Side, said.From, said.StartedAt = roles.GroupMoving, roles.GroupListener, moved
		}
		return said
	}
	small := record(groups.Small)
	small.Roles = slices.Sorted(maps.Keys(groups.InSmall))
	rolestoretest.Serve(t, r.conn, small, record(groups.Rest))
}

// mark writes what fan-out writes for this mark. One that is Unknown is that of a held session.
func (r *rig) mark(t *testing.T, session string, mark rolelease.Mark) {
	t.Helper()
	switch mark.Stands {
	case rolelease.Yes:
		rolestoretest.Mark(t, r.conn, session, mark.Actor, mark.Binding, mark.Number, mark.Sees.Projects)
	case rolelease.No:
		rolestoretest.Resume(t, r.conn, session, mark.EndedAt)
	default:
		r.put(t, native.MarksBucket, native.HeldKeyPrefix+session, nil)
	}
}
