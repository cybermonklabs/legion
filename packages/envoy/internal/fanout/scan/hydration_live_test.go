//go:build natslive

package scan_test

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestFullCollectionDoesNotBlockScanActivationOrHealthyCopies(t *testing.T) {
	for _, retained := range []bool{true, false} {
		name := "retirement retained"
		if !retained {
			name = "no remaining retirement proof"
		}
		t.Run(name, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
			fanouttest.RequireStoresInMemory(t, w.rig)
			collected, healthy := w.sessionIn(t, "ses_collected", 0), w.sessionIn(t, "ses_healthy", 0)
			c := w.heads.Context(collected, native.ProjectScopePerson, false, project)
			c.Register(alpha)
			w.register(t, healthy, ctxN(1), alpha)
			a := w.startArm(t, 0, w.config("replica-a"))
			first := w.topic(t, alpha)
			w.awaitCopies(t, "before collection", collected, ctxN(1), first)
			w.awaitCopies(t, "healthy before collection", healthy, ctxN(1), first)
			w.awaitCheckpoint(t, 0, first)
			a.drain(t)
			retirement := c.Retire()
			collectHydrationContext(t, w, c)
			wantHealthy := []uint64{first}
			if !retained {
				fanouttest.AwaitAgeGap(t, w.ops)
				kept := w.directMail(t, healthy)
				fanouttest.AgeOutControl(t, w.ops, kept)
				fanouttest.AgeOut(t, w.ops, kept)
				wantHealthy = append(wantHealthy, kept)
			}
			b := w.startArm(t, 1, w.config("replica-b"))
			w.awaitOwned(t, b.Arm, "fan-out after full collection")
			w.directMail(t, collected)
			w.notice(t, collected)
			last := w.topic(t, alpha)
			wantHealthy = append(wantHealthy, last)
			w.awaitCopies(t, "healthy after collection", healthy, ctxN(1), wantHealthy...)
			w.awaitCheckpoint(t, 0, last)
			w.requireCopies(t, "collected context remains nonforwarding", collected, ctxN(1), first)
			if !retained {
				ctx, cancel := context.WithTimeout(testnats.Context(t), 3*time.Second)
				done, err := b.Retire(ctx, collected)
				cancel()
				if err != nil || done {
					t.Fatalf("a collected head with no remaining terminal proof must not finish retire: %t, %v", done, err)
				}
			}
			t.Logf("saved registered context survives full collection; retirement at %d retained=%t; checkpoint passes %d", retirement, retained, last)
		})
	}
}

func collectHydrationContext(t *testing.T, w *world, c *fanouttest.HeadContext) {
	t.Helper()
	ctx := testnats.Context(t)
	bucket, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	head := c.Head()
	for part := range head.Parts {
		key, err := native.ContextAuthorityKey(c.SID, c.Ctx, part)
		if err != nil {
			t.Fatal(err)
		}
		if err := bucket.Delete(ctx, key); err != nil {
			t.Fatalf("collect authority %s: %v", key, err)
		}
	}
	for _, digest := range head.Follows {
		key, err := native.ContextTopicKey(c.SID, c.Ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		if err := bucket.Delete(ctx, key); err != nil {
			t.Fatalf("collect text %s: %v", key, err)
		}
	}
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(ctx, key); err != nil {
		t.Fatalf("collect head %s: %v", key, err)
	}
	for _, key := range []string{key, fanouttest.TopicKey(t, c.SID, c.Ctx, alpha)} {
		if _, err := bucket.Get(ctx, key); err != jetstream.ErrKeyDeleted && err != jetstream.ErrKeyNotFound {
			t.Fatalf("collection left %s readable: %v", key, err)
		}
	}
}
