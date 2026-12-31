//go:build testhooks

package session

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

type testerLostAnswer struct {
	jetstream.KeyValue
	armed, lost *atomic.Bool
}

func (l testerLostAnswer) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := l.KeyValue.Update(ctx, key, value, revision)
	if err == nil && key == stopScopeSession && l.armed.CompareAndSwap(true, false) {
		l.lost.Store(true)
		return 0, bus.ErrRequestLostWithConnection
	}
	return written, err
}

func TestTesterALateClaimWhoseWriteDrewNoAnswerLeavesTheRecordItsScopeAndTopics(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		loses bool
	}{
		{"control: the write is answered", false},
		{"the answer is lost", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var armed, lost atomic.Bool
			clock := clocktest.New(time.Now())
			s := stopScopeRig{
				r: openBindingRegistry(t, setupNATS(t), WithSessionClock(clock.Now)),
				known: openKnownOn(t, setupNATS(t).Conn, clock.Now, WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
					return bus.NewKeyValue(kv.Legacy(), testerLostAnswer{kv.WatchHandle(), &armed, &lost}, kv.Streams())
				})),
				clock: clock,
			}
			s.testerRegisters(t, "admission-a", "PRIV")
			late := s.claimsLive(t, "INFRA")
			looks := 0
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				looks++
				entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
				if looks == 1 {
					newer := SessionEntry{MachineID: "edge-a", Title: testerJoinTitle, Projects: []string{"PRIV"}, BrokerToken: true, AdmissionToken: "admission-b"}
					if _, _, putErr := s.r.PutWithin(ctx, stopScopeSession, newer, nil); putErr != nil {
						t.Errorf("store the entry of a registration that finds its record right: %v", putErr)
					}
				}
				return entry, found, err
			}
			armed.Store(row.loses)
			if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: []string{"INFRA"}}, late, live, nil); err != nil {
				t.Fatalf("write the late claim's scope on the known-session record: %v", err)
			}
			if lost.Load() != row.loses || looks < 2 {
				t.Fatalf("UNKNOWN: an answer was lost: %t, want %t; the claim looked at the entry %d times", lost.Load(), row.loses, looks)
			}
			s.requireScope(t, "PRIV")
			s.testerRequireFields(t, true)
		})
	}
}
