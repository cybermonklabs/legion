//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A release's builds hold their object passes under different leases, so two can run at once.
// Each pass has read the row with no node before either writes its node.
func TestTwoObjectPassesAtOnceStateANodeAsOnePassDoes(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name   string
		insert string
	}{
		{"issue", `insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W')`},
		{"document", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CORE-1', 'CORE', 'rolled-md', 'Rolled.md', 'doc', '{"kind":"user","id":"alice"}')`},
		{"ask", `insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Once?')`},
		{"message", `insert into messages (issue_key, author, body, target)
			values (null, '{"kind":"user","id":"alice"}', 'Directly.', 'session:` + rollSession + `')`},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			stated := func(passes int) int {
				database, service := blockIndexService(t)
				facts.LetRowsDiffer(t, database.Pool)
				registerProcess(t, database, previousReleaseCommit)
				reconcileObjectNodes(t, service)
				if _, err := database.Pool.Exec(ctx, kind.insert); err != nil {
					t.Fatalf("write the %s as the release before: %v", kind.name, err)
				}
				release := holdNodeWrites(t, database)
				ended := make(chan error, passes)
				for range passes {
					process := blockIndexProcess(t, storetest.Reopened(t, database, func(*pgxpool.Config) {}), "")
					// The second pass must stand in the lock's queue before the first one's hold ends.
					quickRounds(process)
					go func() {
						_, err := process.ReconcileObjectNodes(ctx)
						ended <- err
					}()
				}
				waitForLockWaiters(t, database, passes)
				release()
				for range passes {
					if err := <-ended; err != nil {
						t.Errorf("one of %d object passes over the %s: %v", passes, kind.name, err)
					}
				}
				requireProjectComplete(t, database, nil, fmt.Sprintf("after %d object passes at once", passes))
				var tuples int
				if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&tuples); err != nil {
					t.Fatal(err)
				}
				return tuples
			}
			if one, two := stated(1), stated(2); one != two {
				t.Errorf("two object passes at once left %d statements, want the %d that one leaves", two, one)
			}
		})
	}
}

func holdNodeWrites(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the holder of the node writes: %v", err)
	}
	release = sync.OnceFunc(func() {
		if err := tx.Rollback(context.Background()); err != nil && err != pgx.ErrTxClosed {
			t.Errorf("release the node writes: %v", err)
		}
	})
	testcleanup.Add(t, release)
	if _, err := tx.Exec(context.Background(), `lock table graph_nodes in share mode`); err != nil {
		t.Fatalf("hold the node writes: %v", err)
	}
	return release
}

func waitForLockWaiters(t *testing.T, database *store.Store, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d object passes to wait for a lock", want), func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(distinct pid) from pg_locks
			where not granted and database = (select oid from pg_database where datname = current_database())
		`).Scan(&waiting); err != nil {
			t.Fatalf("read the waiting passes: %v", err)
		}
		return waiting, waiting == want
	})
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
