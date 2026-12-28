package docs

import (
	"context"
	"sync"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestStoredOrderBackfillStampOverAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	first := liveTree(t, service, artifactID).Children[0].ID()
	if first == "" {
		t.Fatal("the document's first block has no id to repeat")
	}
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob,
		appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
	awaitHeldAppend(t, entered)

	report := service.backfillBlockIDs(context.Background(), artifactID)
	if report.Err != nil {
		t.Fatalf("the backfill failed: %v", report.Err)
	}
	if report.Stamped == 0 {
		t.Fatal("the backfill stamped nothing, so it stored nothing and this test proves nothing")
	}
	release()
	report2 := assertStoredOrder(t, service, artifactID)
	if report2.UpdatesChecked == 0 {
		t.Fatal("the check compared no update, so a clean result means nothing")
	}
}

func TestStoredOrderBackfillDoesNotStoreTheRoomsCommittedEditTwice(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which holds no window between a commit and its mark", service.persistence)
	}
	committed, release := make(chan persistence.Version, 1), make(chan struct{})
	var opened, closed sync.Once
	releaseWorker := func() { closed.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseWorker)
	appends.afterAppendCommit = func(room string, version persistence.Version) {
		held := false
		if room == artifactID {
			opened.Do(func() { held = true })
		}
		if !held {
			return
		}
		committed <- version
		<-release
	}

	first := liveTree(t, service, artifactID).Children[0].ID()
	if first == "" {
		t.Fatal("the document's first block has no id to repeat")
	}
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob,
		appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
	edit := testwait.Receive(t, "bob's edit to commit, which opens the window it is held in", committed)

	var report BlockIDBackfill
	backfilled := make(chan error, 1)
	go func() {
		report = service.backfillBlockIDs(context.Background(), artifactID)
		backfilled <- report.Err
	}()
	waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", backfilled)
	releaseWorker()
	if err := testwait.Receive(t, "backfillBlockIDs to return once the worker was released", backfilled); err != nil {
		t.Fatalf("the backfill failed: %v", err)
	}
	if report.Stamped == 0 {
		t.Fatal("the backfill stamped nothing, so it stored nothing and this test proves nothing")
	}

	var update []byte
	if err := service.store.Pool.QueryRow(context.Background(),
		`select update from doc_updates where artifact_id = $1 and version = $2`, artifactID, int64(edit)).Scan(&update); err != nil {
		t.Fatalf("read the update the room's worker stored: %v", err)
	}
	var rows int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1 and update = $2`, artifactID, update).Scan(&rows); err != nil {
		t.Fatalf("count the rows holding bob's edit: %v", err)
	}
	if rows != 1 {
		t.Errorf("bob's edit is stored in %d rows, want 1: the backfill read the room's queue before it held the document's lock", rows)
	}
	checked := assertStoredOrder(t, service, artifactID)
	if checked.UpdatesChecked == 0 {
		t.Fatal("the check compared no update, so a clean result means nothing")
	}
}
