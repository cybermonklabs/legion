//go:build natslive

package store_test

import (
	"errors"
	"reflect"

	"github.com/sjawhar/envoy/internal/bus"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestSavedContextMetadataSurvivesFullCollection(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	c := fanouttest.ContextHeads(t, w.ops).Context(sid(1), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	cut := c.Register(backfillTopic)
	ctx := testnats.Context(t)
	adapter := store.NewHeadRecords(store.LeaderBucket{Client: w.ops.Leader(store.ContextRecordsStream)}, 1)
	record, err := adapter.Record(ctx, w.storedSource(t, cut), nil)
	if err != nil || record == nil {
		t.Fatalf("read the registration: %+v, %v", record, err)
	}
	state, _ := protocol.ApplyHead(protocol.ContextState{}, false, *record, cut)
	state.CutStreamID, state.RegistrationOrigin, state.RegistrationRevision = "notifications-before-collection", record.Head.Registration.Identity.Origin, record.Revision
	state.Absence = 2 * time.Hour
	presence := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	value, ok := store.ContextStateValue(state, presence)
	if !ok {
		t.Fatal("the registered context has no saved value")
	}
	c.Retire()
	bucket, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	for part := range state.Parts {
		key, err := native.ContextAuthorityKey(c.SID, c.Ctx, part)
		if err != nil {
			t.Fatal(err)
		}
		if err := bucket.Delete(ctx, key); err != nil {
			t.Fatalf("collect authority %s: %v", key, err)
		}
	}
	for _, digest := range state.Follows {
		key, err := native.ContextTopicKey(c.SID, c.Ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		if err := bucket.Delete(ctx, key); err != nil {
			t.Fatalf("collect text %s: %v", key, err)
		}
	}
	head, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(ctx, head); err != nil {
		t.Fatalf("collect head %s: %v", head, err)
	}
	resumed, err := adapter.Resume(ctx, c.SID, c.Ctx, value)
	if err != nil {
		t.Fatalf("full collection must not prevent recovery of valid saved context metadata: %v", err)
	}
	got, ok := store.ContextStateValue(resumed, presence)
	if !ok || !reflect.DeepEqual(got, value) {
		t.Fatalf("saved context metadata changed after collection: got %+v, want %+v", got, value)
	}
	if resumed.Status != listenerwire.FanoutContextStatusRegistered || resumed.Scope.Scope != "" || len(resumed.Topics) != 0 {
		t.Fatalf("collection changed status or granted copy authority: %+v", resumed)
	}
}

func TestHydrationFailureNeverChangesRecoveredMetadata(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	ctx := testnats.Context(t)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	client := &bus.Client{Conn: conn}
	adapter := store.NewHeadRecords(store.LeaderBucket{Client: client}, 1)
	c := fanouttest.ContextHeads(t, w.ops).Context(sid(1), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	cut := c.Register(backfillTopic)
	record, err := adapter.Record(ctx, w.storedSource(t, cut), nil)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := protocol.ApplyHead(protocol.ContextState{}, false, *record, cut)
	value, _ := store.ContextStateValue(st, time.Time{})
	recovered, err := adapter.Resume(ctx, c.SID, c.Ctx, value)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextAuthorityKey(c.SID, c.Ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	unreadable := fanouttest.NoMessageForKey(t, proxy, key, testnats.UntilReleased)
	failed, err := adapter.Hydrate(ctx, c.SID, c.Ctx, recovered)
	if !errors.Is(err, store.ErrKeyUnavailable) || !reflect.DeepEqual(failed, recovered) {
		t.Fatalf("listed unreadable authority must keep the recovered baseline: %+v, %v", failed, err)
	}
	unreadable.Release()
	hydrated, err := adapter.Hydrate(ctx, c.SID, c.Ctx, recovered)
	if err != nil || hydrated.Unhydrated || hydrated.Scope.Scope == "" {
		t.Fatalf("verified hydration did not resume the registered baseline: %+v, %v", hydrated, err)
	}
	bucket, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	failed, err = adapter.Hydrate(ctx, c.SID, c.Ctx, recovered)
	if err == nil || errors.Is(err, store.ErrKeyUnavailable) || !reflect.DeepEqual(failed, recovered) {
		t.Fatalf("proven absent authority must remain distinct and nonforwarding: %+v, %v", failed, err)
	}
	conn.Close()
	failed, err = adapter.Hydrate(ctx, c.SID, c.Ctx, recovered)
	if err == nil || errors.Is(err, store.ErrKeyUnavailable) || !reflect.DeepEqual(failed, recovered) {
		t.Fatalf("transport failure must keep the baseline without absence evidence: %+v, %v", failed, err)
	}
}
