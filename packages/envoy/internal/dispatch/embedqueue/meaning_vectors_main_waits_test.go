package embedqueue

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireBatchOpensNoLongTransaction runs a batch of the queue while holder holds a lock the
// batch's commit would wait for, runs whileHeld, where not nil, once the batch returned with the
// lock still held, lets holder go with release after 6 s, past the five seconds no transaction of
// Dispatch may stay open, and fails if a transaction other than holder's was open five seconds or
// more meanwhile, or if the batch had not returned within 2 s, while the lock was still held: a
// commit that waited for the lock until its 3.5 s statement bound ended it would keep its
// transaction under five seconds too.
func requireBatchOpensNoLongTransaction(t *testing.T, database *store.Store, holder *pgxpool.Conn, whileHeld func(), release string, args ...any) {
	t.Helper()
	ctx := context.Background()
	holderPID := int32(holder.Conn().PgConn().PID())
	samples := make(chan struct{})
	var mu sync.Mutex
	var oldest time.Duration
	var sampled sync.WaitGroup
	sampled.Add(1)
	go func() {
		defer sampled.Done()
		for {
			var seconds float64
			if err := database.Pool.QueryRow(ctx, `select coalesce(max(extract(epoch from clock_timestamp() - xact_start)), 0)::float8
				from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and pid <> $1
				  and xact_start is not null and state <> 'idle'`, holderPID).Scan(&seconds); err == nil {
				mu.Lock()
				oldest = max(oldest, time.Duration(seconds*float64(time.Second)))
				mu.Unlock()
			}
			select {
			case <-samples:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, _, _, _, err := ProcessBatch(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}})
		done <- err
	}()
	var returned time.Duration
	select {
	case err := <-done:
		returned = time.Since(started)
		done <- err
	case <-time.After(6 * time.Second):
	}
	if returned > 0 && whileHeld != nil {
		whileHeld()
	}
	testwait.Span(t, 6*time.Second-time.Since(started), "the holder keeps the lock 6 s, past a transaction's bound, the stimulus the batch's transactions are sampled against; nothing of the batch shows the hold has lasted it")
	if _, err := holder.Exec(ctx, release, args...); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the batch once the holder let go", done); err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if returned == 0 || returned > 2*time.Second {
		t.Errorf("the batch returned after %s with the lock held 6s (0: not while it was held), want within 2 s", returned)
	}
	close(samples)
	sampled.Wait()
	if oldest >= 5*time.Second {
		t.Fatalf("a transaction of the batch stayed open %s while the holder held its lock 6s, want under 5 s", oldest)
	}
	t.Logf("the oldest transaction of the batch was open %s while the holder held its lock 6s", oldest)
}

// While the meaning vector fill holds an issue's owner key, a batch of the queue that embeds the
// issue's row keeps no transaction open five seconds or more: its commit runs the vector trigger,
// which takes that key.
func TestAnEmbeddingCommitWaitsInNoTransactionForAMeaningOwnerKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "MWQ-1"
	seedIssue(t, database, "MWQ", key, "An issue whose owner key the fill holds")
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	const ownerKey = `hashtextextended('meaning_vectors:issue/' || $1::text, 0)`
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(`+ownerKey+`)`, key); err != nil {
		t.Fatal(err)
	}
	requireBatchOpensNoLongTransaction(t, database, holder, nil, `select pg_advisory_unlock(`+ownerKey+`)`, key)
}

// While a partition attach holds the meaning vectors' default partition ACCESS EXCLUSIVE, a batch
// of the queue that embeds an issue of a project with no partition of its own returns while the
// partition is still held and keeps no transaction open five seconds or more: its commit's vector
// trigger queues an owner repair in place of a copy and takes no lock of the default partition
// (migration 20261216010614). With the partition still held, the issue's row holds its vector, so
// the batch committed rather than being refused and leaving the row owed, and the queue holds one
// entry awaiting MWD's partition; once it is let go, the default partition holds no row of MWD.
func TestAnEmbeddingCommitOfAProjectWithNoPartitionTakesNoDefaultPartition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "MWD", "MWD-1", "An issue of a project with no partition")
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	requireBatchOpensNoLongTransaction(t, database, holder, func() {
		var embedded bool
		var awaiting int
		if err := database.Pool.QueryRow(ctx, `select
			(select embedding is not null from embeddings where kind = 'issue' and id = 'MWD-1'),
			(select count(*) from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = 'MWD-1' and awaiting_partition = 'MWD')`).
			Scan(&embedded, &awaiting); err != nil {
			t.Fatal(err)
		}
		if !embedded || awaiting != 1 {
			t.Errorf("with the default partition held, MWD-1's row holds a vector: %t, and %d entries await MWD's partition; want a vector and one entry", embedded, awaiting)
		}
	}, `rollback`)
	var inDefault int
	if err := database.Pool.QueryRow(ctx, `select count(*) from only meaning_vectors_default where project_key = 'MWD'`).Scan(&inDefault); err != nil {
		t.Fatal(err)
	}
	if inDefault != 0 {
		t.Fatalf("the default partition holds %d rows of MWD, want none", inDefault)
	}
}
