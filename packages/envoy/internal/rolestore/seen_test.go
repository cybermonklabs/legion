package rolestore_test

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

const leaseReads = "$JS.API.STREAM.MSG.GET." + leasesStream

type memoryScene struct {
	*testing.T
	*rig
	seen          *rolestore.SeenLeases
	stores        roleservice.Stores
	older, newer  []byte
	olderRevision uint64
}

// newMemoryScene has the older lease in the store.
func newMemoryScene(t *testing.T, r *rig) *memoryScene {
	r.empty(t, leasesStream)
	s := &memoryScene{T: t, rig: r, seen: rolestore.NewSeenLeases(time.Now)}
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

// opens opens the stores on one more connection of the same process.
func (s *memoryScene) opens(url string) roleservice.Stores {
	s.Helper()
	stores, end, err := rolestore.Open(testwait.Context(s.T), s.client(s.T, url), s.conn, s.seen, nil, nil, slog.New(slog.DiscardHandler))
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
	// The bucket is made anew after the note, so a lease that was read before it must not stand against an empty one.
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
