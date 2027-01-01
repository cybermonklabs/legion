//go:build testhooks

package session

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

type afterClaimWrite struct {
	jetstream.KeyValue
	armed *atomic.Bool
	then  func() (lost bool)
}

func (a afterClaimWrite) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := a.KeyValue.Update(ctx, key, value, revision)
	if err == nil && key == stopScopeSession && a.armed.CompareAndSwap(true, false) && a.then() {
		return 0, bus.ErrRequestLostWithConnection
	}
	return written, err
}

// TestALateClaimGivesNoTopicToTheRecordOfAnotherProject: a claim of INFRA has read the entry of a session
// that follows two topics under PRIV, and a newer registration then stores its own entry. The claim's write
// takes the topics off the record, and its second look gives the record the newer scope. The topics come
// back where that scope is PRIV's and the session left none in between, and never where it is another
// project's.
func TestALateClaimGivesNoTopicToTheRecordOfAnotherProject(t *testing.T) {
	t.Parallel()
	const left = "notifications.team.two"
	both := []string{"notifications.team.one", left}
	for _, row := range []struct {
		name          string
		newer         string
		loses, leaves bool
		want          []string
	}{
		{"control: a newer one of PRIV", "PRIV", false, false, both},
		{"control: a newer one of PRIV, and the answer is lost", "PRIV", true, false, both},
		{"a newer one of PRIV, and the session leaves a topic: no topic until the next heartbeat", "PRIV", false, true, nil},
		{"a newer one of PRIV, the answer is lost, and the session leaves a topic: no topic until the next heartbeat", "PRIV", true, true, nil},
		{"a newer one of OTHER", "OTHER", false, false, nil},
		{"a newer one of OTHER, and the answer is lost", "OTHER", true, false, nil},
		{"a newer one of OTHER, and the session leaves a topic", "OTHER", false, true, nil},
		{"a newer one of OTHER, the answer is lost, and the session leaves a topic", "OTHER", true, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var armed, wrote atomic.Bool
			var s stopScopeRig
			then := func() bool {
				wrote.Store(true)
				if row.leaves {
					s.unfollows(t, left)
				}
				return row.loses
			}
			clock := clocktest.New(time.Now())
			s = stopScopeRig{
				r: openBindingRegistry(t, setupNATS(t), WithSessionClock(clock.Now)),
				known: openKnownOn(t, setupNATS(t).Conn, clock.Now, WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
					return bus.NewKeyValue(kv.Legacy(), afterClaimWrite{kv.WatchHandle(), &armed, then}, kv.Streams())
				})),
				clock: clock, machine: "edge-a", topics: both,
			}
			s.registers(t, "admission-a", "PRIV")
			late := s.claimsLive(t, "INFRA")
			looks := 0
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				looks++
				entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
				if looks == 1 {
					s.registersLive(t, "admission-b", row.newer)
				}
				return entry, found, err
			}
			armed.Store(true)
			if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: []string{"INFRA"}}, late, live, nil); err != nil {
				t.Fatalf("write the late claim's scope on the known-session record: %v", err)
			}
			if !wrote.Load() || looks < 2 {
				t.Fatalf("setup: the claim wrote the record: %t, and looked at the entry %d times", wrote.Load(), looks)
			}
			s.requireScope(t, row.newer)
			if record := storedRecord(t, s.known, stopScopeSession); !slices.Equal(record.Topics, row.want) {
				t.Errorf("the record of %s names %v, want %v", row.newer, record.Topics, row.want)
			}
		})
	}
}
