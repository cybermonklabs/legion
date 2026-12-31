//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWriteForksFromTheStoreWhenARoomThatLoadedBeforeADeletePublishesAfterTheFirstLookup(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
	store := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = store, stagedAhead
	service := New(deps)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
	closeDocumentRoom(t, service, artifactID)

	reached, resume := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && held.CompareAndSwap(false, true) {
			close(reached)
			<-resume
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to read the count of deletes and be held there", reached)

	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}

	store.during = func() {
		close(resume)
		testwait.Until(t, "the held load to publish its room", func() (int, bool) {
			return 0, service.srv.GetDoc(artifactID) != nil
		})
	}
	store.armed.Store(true)
	ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
	err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, madeAt(1))
		return err
	})
	if err != nil {
		t.Fatalf("a write that met a room loaded before the document's delete: %v, want it forked from the store and stored", err)
	}
	if store.armed.Load() {
		t.Fatal("the write never read the store, so its second lookup was not the one under test")
	}
	if err := testwait.Receive(t, "the room's load to return", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if got := storedMarkdown(t, database, artifactID); !strings.Contains(got, "Charlie paragraph.") {
		t.Fatalf("the store holds %q, want the write's edit", got)
	}
	waitForRefusedAppendClose(t, service)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatalf("the room that loaded before the delete is still resident: it serves a document the store does not hold")
	}
}
