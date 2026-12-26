//go:build natslive

package router_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestFullCollectionDoesNotBlockRouterActivationOrHealthyCopies(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	collected, healthy := w.sessionIn(t, "ses_collected", 1), w.sessionIn(t, "ses_healthy", 0)
	c := w.heads.Context(collected, native.ProjectScopePerson, false, project)
	c.Register(alpha)
	w.register(t, healthy, ctxN(1), alpha)
	_, owners := w.startOwners(t, 0, w.config("owners-a"))
	_, router := w.startRouter(t, 1, w.config("router-a"))
	first := w.topic(t, alpha)
	w.awaitCopies(t, "before collection", collected, ctxN(1), first)
	w.awaitCopies(t, "healthy before collection", healthy, ctxN(1), first)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, first)
	router.drained(t)
	owners.drained(t)
	c.Retire()
	bucket, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for part := range c.Head().Parts {
		key, err := native.ContextAuthorityKey(c.SID, c.Ctx, part)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	for _, digest := range c.Head().Follows {
		key, err := native.ContextTopicKey(c.SID, c.Ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	head, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range append(keys, head) {
		if err := bucket.Delete(testnats.Context(t), key); err != nil {
			t.Fatal(err)
		}
	}
	w.startOwners(t, 1, w.config("owners-b"))
	w.startRouter(t, 2, w.config("router-b"))
	w.directMail(t, collected)
	last := w.topic(t, alpha)
	w.awaitCopies(t, "healthy after full collection", healthy, ctxN(1), first, last)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, last)
	w.requireCopies(t, "collected context remains nonforwarding", collected, ctxN(1), first)
}
