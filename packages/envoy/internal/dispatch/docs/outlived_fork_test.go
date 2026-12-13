package docs

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A live write takes the document's lock, reads the document's count of deletes under it, and
// looks for the room it forks from twice: first, and again once a cold fork has read the store,
// since a browser's room load takes no lock the write holds and can publish a room in between. A
// room whose load read the count before a delete and was published after the first lookup is what
// the second finds: its instance is behind the count the write read, so it is stale, and a warm
// fork of it would flush its queue or append its own update, which the gate refuses for the count
// (gateAppend), and the write would answer 500 where the store can serve it - the restore's write
// of the document's ask states among them. The second lookup drops such an instance as the first
// does, and the write forks from the store.
func TestAWriteForksFromTheStoreWhenARoomThatLoadedBeforeADeletePublishesAfterTheFirstLookup(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
	store := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = store, stagedAhead
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
	closeDocumentRoom(t, service, artifactID)

	// A browser's room load reads the count of deletes, 0, checks it, and is held there,
	// unpublished: ygo reports a loading room as absent, so the write's first lookup finds none.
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

	// The write reads the store for its cold fork; inside that read the held load goes on and
	// publishes its room, which the write's second lookup then finds.
	store.during = func() {
		close(resume)
		testwait.Until(t, "the held load to publish its room", func() (int, bool) {
			return 0, service.srv.GetDoc(artifactID) != nil
		})
	}
	store.armed.Store(true)
	ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
	err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}, nil)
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
