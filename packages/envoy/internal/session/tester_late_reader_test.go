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

type testerAfterClaimWrite struct {
	jetstream.KeyValue
	armed *atomic.Bool
	then  func() (lost bool)
}

func (a testerAfterClaimWrite) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := a.KeyValue.Update(ctx, key, value, revision)
	if err == nil && key == stopScopeSession && a.armed.CompareAndSwap(true, false) && a.then() {
		return 0, bus.ErrRequestLostWithConnection
	}
	return written, err
}

func TestTesterALateClaimGivesNoTopicToTheRecordOfAnotherProject(t *testing.T) {
	t.Parallel()
	left := testerJoinTopics[:1]
	for _, row := range []struct {
		name          string
		newer         string
		loses, leaves bool
		want          []string
	}{
		{"control: a newer one of PRIV", "PRIV", false, false, testerJoinTopics},
		{"control: a newer one of PRIV, and the answer is lost", "PRIV", true, false, testerJoinTopics},
		{"a newer one of PRIV, and the session leaves a topic", "PRIV", false, true, left},
		{"a newer one of PRIV, the answer is lost, and the session leaves a topic", "PRIV", true, true, left},
		{"a newer one of OTHER", "OTHER", false, false, nil},
		{"a newer one of OTHER, and the answer is lost", "OTHER", true, false, nil},
		{"a newer one of OTHER, and the session leaves a topic", "OTHER", false, true, nil},
		{"a newer one of OTHER, the answer is lost, and the session leaves a topic", "OTHER", true, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var armed, wrote atomic.Bool
			var s stopScopeRig
			newer := SessionEntry{MachineID: "edge-a", Title: testerJoinTitle, Projects: []string{row.newer}, BrokerToken: true, AdmissionToken: "admission-b"}
			then := func() bool {
				wrote.Store(true)
				if row.leaves {
					rows := func(context.Context) ([]string, bool, error) { return left, true, nil }
					if err := s.known.ReconcileTopicsWithin(testwait.Context(t), stopScopeSession, newer, true, rows, nil, nil); err != nil {
						t.Errorf("the session leaves a topic: %v", err)
					}
				}
				return row.loses
			}
			clock := clocktest.New(time.Now())
			s = stopScopeRig{
				r: openBindingRegistry(t, setupNATS(t), WithSessionClock(clock.Now)),
				known: openKnownOn(t, setupNATS(t).Conn, clock.Now, WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
					return bus.NewKeyValue(kv.Legacy(), testerAfterClaimWrite{kv.WatchHandle(), &armed, then}, kv.Streams())
				})),
				clock: clock, machine: "edge-a",
			}
			s.testerRegisters(t, "admission-a", "PRIV")
			late := s.claimsLive(t, "INFRA")
			looks := 0
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				looks++
				entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
				if looks == 1 {
					if _, _, putErr := s.r.PutWithin(ctx, stopScopeSession, newer, nil); putErr != nil {
						t.Errorf("store the entry of the newer registration: %v", putErr)
					}
				}
				return entry, found, err
			}
			armed.Store(true)
			if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: []string{"INFRA"}}, late, live, nil); err != nil {
				t.Fatalf("write the late claim's scope on the known-session record: %v", err)
			}
			if !wrote.Load() || looks < 2 {
				t.Fatalf("UNKNOWN: the claim wrote the record: %t, and looked at the entry %d times", wrote.Load(), looks)
			}
			s.requireScope(t, row.newer)
			if record := storedRecord(t, s.known, stopScopeSession); !slices.Equal(record.Topics, row.want) {
				t.Errorf("the record of %s names %v, want %v", row.newer, record.Topics, row.want)
			}
		})
	}
}
