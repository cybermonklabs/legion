package rolestore_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

const leaseReads = "$JS.API.STREAM.MSG.GET." + leasesStream

type memoryScene struct {
	*testing.T
	*rig
	seen          *rolestore.Seen
	stores        roleservice.Stores
	older, newer  []byte
	olderRevision uint64
}

func newMemoryScene(t *testing.T, r *rig) *memoryScene {
	r.empty(t, leasesStream)
	s := &memoryScene{T: t, rig: r, seen: rolestore.NewSeen(time.Now)}
	s.stores = s.opens(r.cluster.URL())
	now := time.Now().Truncate(time.Millisecond)
	for i, value := range []*[]byte{&s.older, &s.newer} {
		var err error
		*value, err = rolelease.EncodeLease(rolelease.Lease{Role: rolelease.Role{Project: "ACME", Name: "reviewer"}, Epoch: uint64(now.UnixMicro()) + uint64(i), ReleasedAt: now})
		if err != nil {
			t.Fatal(err)
		}
	}
	r.put(t, bus.RoleLeasesBucket, role, s.older)
	s.olderRevision = r.last(t, leasesStream)
	return s
}

func (s *memoryScene) opens(url string) roleservice.Stores {
	s.Helper()
	stores, end, err := rolestore.Open(testwait.Context(s.T), s.client(s.T, url), s.calls, s.seen, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		s.Fatal(err)
	}
	s.Cleanup(end)
	return stores
}

func (s *memoryScene) writesTheNewer() {
	s.Helper()
	if landed, err := s.stores.Leases.Write(s.Context(), role, s.newer, s.olderRevision); err != nil || !landed {
		s.Fatalf("the write of the newer lease: %t (%v)", landed, err)
	}
}

func (s *memoryScene) hidesTheNewest() {
	s.Helper()
	if err := s.js.DeleteMsg(leasesStream, s.last(s.T, leasesStream)); err != nil {
		s.Fatal(err)
	}
}

func (s *memoryScene) refuses(record roleservice.Record, err error) {
	s.Helper()
	if err == nil || !strings.Contains(err.Error(), "older lease") {
		s.Errorf("the leader names the older lease, and the read is %+v (%v)", record, err)
	}
}

func (s *memoryScene) notes(lostAt time.Time) {
	group := roleservice.Group{Side: roleservice.SideService, LeasesLostAt: lostAt}
	s.serve(s.T, roleservice.Groups{Small: group, Rest: group})
	if _, err := s.stores.Groups.Read(s.Context()); err != nil {
		s.Error(err)
	}
}

func TestWhatAProcessKnowsOfALease(t *testing.T) {
	r := start(t)
	t.Run("an older one is refused since it wrote the newer one", func(t *testing.T) {
		s := newMemoryScene(t, r)
		s.writesTheNewer()
		s.hidesTheNewest()
		s.refuses(s.stores.Leases.Read(t.Context(), role))
	})
	t.Run("an older one is refused also after a newer one that this release cannot decode", func(t *testing.T) {
		s := newMemoryScene(t, r)
		s.writesTheNewer()
		newer := s.last(t, leasesStream)
		later := []byte(`{"v":2,"what":"a later release wrote"}`)
		r.put(t, bus.RoleLeasesBucket, role, later)
		if record, err := s.stores.Leases.Read(t.Context(), role); err != nil || !bytes.Equal(record.Value, later) {
			t.Fatalf("the lease of a later release is read as %+v (%v)", record, err)
		}
		s.hidesTheNewest()
		if err := s.js.DeleteMsg(leasesStream, newer); err != nil {
			t.Fatal(err)
		}
		s.refuses(s.stores.Leases.Read(t.Context(), role))
	})
	t.Run("an older one is refused since another call wrote the newer one between two tries", func(t *testing.T) {
		s := newMemoryScene(t, r)
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), leaseReads)
		leases := s.opens(relay.URL()).Leases
		relay.Arm(1000)
		type result struct {
			record roleservice.Record
			err    error
		}
		ended := make(chan result, 1)
		go func() {
			record, err := leases.Read(t.Context(), role)
			ended <- result{record, err}
		}()
		testnats.AwaitSent(t, relay, 1, "the read", ended)
		s.writesTheNewer()
		s.hidesTheNewest()
		relay.Arm(0)
		got := testwait.Receive(t, "the read to end", ended)
		s.refuses(got.record, got.err)
	})
	t.Run("a value under the revision that it had in a former bucket is read by itself", func(t *testing.T) {
		r.lose(t, leasesStream)
		s := newMemoryScene(t, r)
		whole := func(held roleservice.HeldLeases) map[string][]byte {
			t.Helper()
			return testwait.Until(t, "the copy to be whole", func() (map[string][]byte, bool) {
				all, err := held.All(testwait.Context(t))
				return all, err == nil
			})
		}
		if all := whole(s.stores.Held); !bytes.Equal(all[role], s.older) {
			t.Fatalf("the copy holds %q, want the lease", all)
		}
		r.lose(t, leasesStream)
		r.spoil(t, leasesStream, role, "an error")
		if again := r.last(t, leasesStream); again != s.olderRevision {
			t.Fatalf("the value in the new bucket has revision %d, want %d as before", again, s.olderRevision)
		}
		all := whole(s.opens(r.cluster.URL()).Held)
		if value, listed := all[role]; !listed || value != nil {
			t.Errorf("the copy of the new bucket holds %q, want a role whose lease nobody can know", all)
		}
	})
	t.Run("a crossed answer leaves nothing behind", func(t *testing.T) {
		s := newMemoryScene(t, r)
		const other = "ACME.writer"
		r.put(t, bus.RoleLeasesBucket, other, s.newer)
		var crossed atomic.Bool
		leases := s.opens(testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), leaseReads, func(data []byte) ([]byte, error) {
			if crossed.Load() {
				return bytes.Replace(data, []byte(role), []byte(other), 1), nil
			}
			return data, nil
		}).URL()).Leases
		crossed.Store(true)
		if record, err := leases.Read(t.Context(), role); !errors.Is(err, bus.ErrCrossed) {
			t.Errorf("a read that is answered for %s: %+v (%v), want %v", other, record, err, bus.ErrCrossed)
		}
		crossed.Store(false)
		if record, err := leases.Read(t.Context(), role); err != nil || !bytes.Equal(record.Value, s.older) || record.Revision != s.olderRevision {
			t.Errorf("then the role's own lease is read as %+v (%v), want revision %d", record, err, s.olderRevision)
		}
	})
	t.Run("one that was asked for before a noted loss is forgotten", func(t *testing.T) {
		s := newMemoryScene(t, r)
		s.notes(time.Time{})
		var once sync.Once
		leases := s.opens(testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), leaseReads, func(data []byte) ([]byte, error) {
			once.Do(func() { s.notes(time.Now().Add(-time.Hour).Truncate(time.Millisecond)) })
			return data, nil
		}).URL()).Leases
		if record, err := leases.Read(t.Context(), role); err != nil || !record.Found {
			t.Fatalf("the read that meets the note is %+v (%v)", record, err)
		}
		once.Do(func() { t.Error("the read asked the leader for nothing") })
		r.empty(t, leasesStream)
		if record, err := s.stores.Leases.Read(t.Context(), role); err != nil || record.Found {
			t.Errorf("in the new bucket the lease is %+v (%v), want none", record, err)
		}
	})
}

func TestAnOlderGroupRecordIsNotFollowed(t *testing.T) {
	r := start(t)
	seen := rolestore.NewSeen(time.Now)
	opens := func(url string, seen *rolestore.Seen) roleservice.Stores {
		t.Helper()
		stores, end, err := rolestore.Open(testwait.Context(t), r.client(t, url), r.calls, seen, nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(end)
		return stores
	}
	first := opens(r.cluster.Servers[0].URL(), seen)
	records := func(side roleservice.Side, restored time.Time) {
		group := roleservice.Group{Side: side, RestoredAt: restored}
		r.serve(t, roleservice.Groups{Small: group, Rest: group})
	}
	names := func(when string, stores roleservice.Stores, want roleservice.Side) {
		t.Helper()
		if got, err := stores.Groups.Read(testwait.Context(t)); err != nil || got.Small.Side != want || got.Rest.Side != want {
			t.Errorf("%s: the groups are %+v (%v), want side %d", when, got, err, want)
		}
	}
	refuses := func(when string) {
		t.Helper()
		again := opens(r.cluster.Servers[1].URL(), seen)
		for connection, stores := range map[string]roleservice.Stores{"the first": first, "a new": again} {
			got, err := stores.Groups.Read(testwait.Context(t))
			if err != nil || got.Small.Side != roleservice.SideMissing || got.Rest.Side != roleservice.SideMissing || got.StoreTime.IsZero() {
				t.Errorf("%s, over %s connection: the groups are %+v (%v), want no record and the time of the store", when, connection, got, err)
			}
		}
	}

	records(roleservice.SideListener, time.Time{})
	records(roleservice.SideService, time.Time{})
	names("the newest", first, roleservice.SideService)

	r.spoil(t, groupsStream, bus.RoleGroupRest, "an error")
	names("a spoiled value on top", first, roleservice.SideService)
	records(roleservice.SideListener, time.Time{})
	names("a move back", first, roleservice.SideListener)
	records(roleservice.SideService, time.Time{})
	names("a move again", first, roleservice.SideService)

	newest := r.last(t, groupsStream)
	for _, sequence := range []uint64{newest, newest - 1} {
		if err := r.js.DeleteMsg(groupsStream, sequence); err != nil {
			t.Fatal(err)
		}
	}
	refuses("the leader names the older records")
	names("a process that has read nothing", opens(r.cluster.URL(), rolestore.NewSeen(time.Now)), roleservice.SideListener)
	r.spoil(t, groupsStream, bus.RoleGroupSmall, "an error")
	last := r.last(t, groupsStream)
	refuses("a spoiled value lies on an older record")
	if now := r.last(t, groupsStream); now != last {
		t.Errorf("an older record was put back: the stream went from %d to %d", last, now)
	}
	r.empty(t, groupsStream)
	refuses("the leader names none")

	rolestoretest.Delete(t, r.conn, groupsStream)
	rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[groupsStream])
	records(roleservice.SideListener, time.Time{})
	refuses("the store was made again without a note")
	records(roleservice.SideListener, time.Now().Truncate(time.Millisecond))
	names("the store was made again and a restore is noted", opens(r.cluster.URL(), seen), roleservice.SideListener)
}
