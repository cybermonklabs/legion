package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestAWriteOverARepublishedRecordReplacesItAtItsTrueSequence(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg := openRegistry(t, conn)
	ctx := context.Background()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.InterestBucket, err)
	}
	forge := func(t *testing.T, victim string) uint64 {
		t.Helper()
		value := interestFixture(t, victim, Interest{SessionID: victim, MachineID: "edge-a", Topics: []string{bindingPrivTopic, bindingPubTopic}}, reg.now)
		stored := testnats.RepublishesKey(t, conn, bus.InterestBucket, victim, value)
		awaitInterestApplied(t, reg, victim, stored)
		if entry, err := kv.Get(victim); err != nil || entry.Revision() == stored {
			t.Fatalf("a direct get of %s answers revision %v (%v), stored at %d: want another stream's sequence, or the control shows nothing to correct", victim, entry, err, stored)
		}
		return stored
	}
	own := Interest{MachineID: "edge-a", Dir: "/priv"}
	t.Run(plannedWrite, func(t *testing.T) {
		victim := "ses_republished_planned"
		own.SessionID = victim
		if _, err := reg.UpsertWithin(ctx, own, []string{bindingPrivTopic}, nil); err != nil {
			t.Fatalf("register %s: %v", victim, err)
		}
		stored := forge(t, victim)
		row, err := reg.UpsertWithin(ctx, own, []string{bindingPrivTopic}, nil)
		if err != nil {
			t.Fatalf("%s for %s over the record republished at %d: %v", plannedWrite, victim, stored, err)
		}
		requireOwnRow(t, row, victim, plannedWrite)
		bucket, revision, err := reg.RefreshAt(ctx, victim)
		if err != nil || revision <= stored {
			t.Fatalf("the bucket's row of %s is %+v at revision %d (%v), want one written after the record republished at %d", victim, bucket, revision, err, stored)
		}
		requireOwnRow(t, bucket, victim, "the bucket's row of "+victim)
	})
	t.Run("the deregistration", func(t *testing.T) {
		victim := "ses_republished_deregistered"
		own.SessionID = victim
		if _, err := reg.Upsert(own, []string{bindingPrivTopic}); err != nil {
			t.Fatalf("register %s: %v", victim, err)
		}
		stored := forge(t, victim)
		if _, err := reg.Remove(ctx, victim, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("deregister %s over the record republished at %d: %v", victim, stored, err)
		}
		requireRowWithNoTopics(t, kv, victim, "edge-a", "the deregistration")
	})
}
