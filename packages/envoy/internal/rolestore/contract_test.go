package rolestore_test

import (
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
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
			stores := open(t, presenceStream)
			back := func(ago time.Duration) { rolestoretest.WriterBack(t, r.conn, ago) }
			back(time.Hour)
			return storetest.PresenceRig{
				Store: stores.Presence, Back: back,
				Seen:  func(session, process string) { r.seen(t, session, process) },
				Takes: func(session, process string, modes ...string) { r.takes(t, session, process, modes...) },
				Gone:  func(session, process string) { r.drop(t, native.PresenceBucket, presenceKey(t, session, process)) },
				Lose:  func() { r.lose(t, presenceStream); back(time.Hour) },
			}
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
	t.Run("notices without the calls", func(t *testing.T) {
		r.empty(t, bus.Stream)
		calls := r.clientAs(t, r.cluster.URL(), r.pusher)
		stores, end, err := rolestore.Open(t.Context(), client, calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(end)
		calls.Close()
		if err := stores.Notices.Push(t.Context(), storetest.PushSubject, nil); !errors.Is(err, nats.ErrConnectionClosed) {
			t.Errorf("a push says %v, want %v", err, nats.ErrConnectionClosed)
		}
		if err := stores.Notices.Store(t.Context(), storetest.NoticeSubject, "notice.role.3", nil); err != nil {
			t.Errorf("store a notice: %v", err)
		}
		if stored, err := testnats.StoredMessages(r.js, bus.Stream); err != nil || len(stored) != 1 {
			t.Errorf("%d notices are stored (%v), want one", len(stored), err)
		}
	})
	t.Run("held", func(t *testing.T) {
		storetest.TestHeld(t, func(t *testing.T) storetest.HeldRig {
			stores := open(t, leasesStream)
			return storetest.HeldRig{Leases: stores.Leases, Held: stores.Held, Lose: func() { r.lose(t, leasesStream) }}
		})
	})
	t.Run("holders", func(t *testing.T) {
		storetest.TestHolderMarks(t, func(t *testing.T) roleservice.HolderMarks { return open(t, bus.Stream).Holders })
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
		return roles.Group{
			Side: sides[group.Side], From: sides[group.From],
			StartedAt: group.StartedAt, LeasesLostAt: group.LeasesLostAt, RestoredAt: group.RestoredAt,
		}
	}
	small := record(groups.Small)
	small.Roles = slices.Sorted(maps.Keys(groups.InSmall))
	rolestoretest.Serve(t, r.conn, small, record(groups.Rest))
}
