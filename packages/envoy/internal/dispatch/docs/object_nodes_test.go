package docs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestADocumentLeftToTheIndexGetsItWhileAnObjectPassRuns(t *testing.T) {
	t.Parallel()
	const interval = 24 * time.Hour
	database, service := blockIndexService(t)
	ref := uploadAsThePreviousRelease(t, database, "rolled-md", "Rolled.md")
	registerProcess(t, database, previousReleaseCommit)
	release := holdOwnerOfThePass(t, database)

	left := NewLeftBlockIndexes()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		release()
		cancel()
		running.Wait()
	})
	indexLeases, objectLeases := storetest.Leases(t, database.Pool), storetest.Leases(t, database.Pool)
	running.Go(func() { service.RunObjectNodes(ctx, objectLeases, interval) })
	running.Go(func() { service.RunBlockIndexReconciliation(ctx, indexLeases, left, interval) })
	waitForHeldOwnerLock(t, service, store.IssueOwner("CORE-1"), make(chan error))

	document := createOwedDocument(t, database, service, "CORE-2", "", "large", "# Large\n\nA paragraph.\n", "")
	settle(t, database, document)
	left.Notify(document)
	waitFor(t, 10*time.Second, "the document left to the index to be indexed while the object pass runs", func() bool {
		owed, err := service.owesBlockIndex(ctx, database.Pool, document)
		if err != nil {
			t.Fatal(err)
		}
		return !owed
	})
	release()
	waitFor(t, 10*time.Second, "the object pass to write the node of the previous release's document", func() bool {
		_, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, ref)
		if err != nil {
			t.Fatal(err)
		}
		return held
	})
}

func TestADebtRecordedWhileAnObjectPassRunsStaysForTheNext(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	appendIssueEvent(t, database)
	previousLeaves := registerProcess(t, database, previousReleaseCommit)
	awaitedBlockIndexTick(t, service)
	uploadAsThePreviousRelease(t, database, "rolled-md", "Rolled.md")
	release := holdOwnerOfThePass(t, database)
	ended := make(chan error, 1)
	go func() {
		_, err := service.ReconcileObjectNodes(ctx)
		ended <- err
	}()
	waitForHeldOwnerLock(t, service, store.IssueOwner("CORE-1"), ended)

	if _, err := service.readEventsAfterCursor(ctx, &BlockIndexTick{}); err != nil {
		t.Fatalf("record the debt beside the running pass: %v", err)
	}
	if debt, err := service.readObjectPassDebt(ctx); err != nil || debt.recorded == nil {
		t.Fatalf("the events read beside the running pass recorded no debt (%+v, %v), so this test shows nothing", debt, err)
	}
	previousLeaves()
	release()
	if err := <-ended; err != nil {
		t.Fatalf("object pass: %v", err)
	}
	if !objectPassOwed(t, service) {
		t.Error("the pass cleared a debt recorded after it began, so the rows it had read past wait for the interval")
	}
	reconcileObjectNodes(t, service)
	if objectPassOwed(t, service) {
		t.Error("the next pass left the debt, want it cleared")
	}
}

func holdOwnerOfThePass(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the holder of CORE-1's owner lock: %v", err)
	}
	release = sync.OnceFunc(func() {
		if err := tx.Rollback(context.Background()); err != nil && err != pgx.ErrTxClosed {
			t.Errorf("release CORE-1's owner lock: %v", err)
		}
	})
	testcleanup.Add(t, release)
	if _, err := tx.Exec(context.Background(), `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatalf("let the holder of CORE-1's owner lock outlast the idle bound: %v", err)
	}
	if err := store.LockOwner(context.Background(), tx, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("hold CORE-1's owner lock: %v", err)
	}
	return release
}
