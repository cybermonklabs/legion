package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// labelGraph gives LABL's issue a vector, makes LABL's partition and builds its graph, and answers
// the partition as a search reads it, after deleting the issue's copy, so the partition holds one
// dead row a VACUUM removes.
func labelGraph(t *testing.T, db *Store) MeaningVectorIndex {
	t.Helper()
	ctx := context.Background()
	execFixture(t, ctx, db, "embed the issue", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'text', 'h', 'h', ('[1,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector, 'model', now())`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "delete the issue's copy", `delete from meaning_vectors where project_key = 'LABL'`)
	// A backend reports its counts to the statistics within a second of going idle.
	for deadline := time.Now().Add(10 * time.Second); deadRows(t, db) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the statistics never counted the deleted copy as a dead row, so no check here can see a VACUUM")
		}
	}
	read, err := ReadMeaningVectorIndexes(ctx, db.Pool, []string{"LABL"})
	if err != nil || len(read) != 1 {
		t.Fatalf("read LABL's graph: %v, %v", read, err)
	}
	return read[0]
}

// deadRows is the dead rows the statistics count in LABL's partition, read in a fresh snapshot of
// them.
func deadRows(t *testing.T, db *Store) int64 {
	t.Helper()
	var dead int64
	if err := pgx.BeginFunc(context.Background(), db.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `select pg_stat_get_dead_tuples('meaning_vectors_p_labl'::regclass)`).Scan(&dead)
	}); err != nil {
		t.Fatal(err)
	}
	return dead
}

// TestACleanWaitsForAnOlderSnapshot holds CleanMeaningVectorPartition to running no VACUUM while a
// transaction of this login that began before the call holds a snapshot, which would keep VACUUM
// from removing the rows the owner repairs deleted: with such a transaction open it answers false
// after its wait, and the partition's dead row stays. The control is the same call once that
// transaction ends, which VACUUMs and removes it.
func TestACleanWaitsForAnOlderSnapshot(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	index := labelGraph(t, db)
	old, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `select count(*) from projects`); err != nil {
		t.Fatalf("take the older snapshot: %v", err)
	}
	started := time.Now()
	cleaned, err := db.CleanMeaningVectorPartition(ctx, index, 3*time.Second)
	if err != nil || cleaned {
		t.Fatalf("with an older snapshot open the clean answered %t, %v; want false after its wait", cleaned, err)
	}
	if waited := time.Since(started); waited < 2*time.Second {
		t.Errorf("the clean answered after %s, before its wait of 3s passed", waited)
	}
	if dead := deadRows(t, db); dead == 0 {
		t.Errorf("with an older snapshot open the partition counts no dead row, so a VACUUM ran")
	}
	if err := old.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	cleaned, err = db.CleanMeaningVectorPartition(ctx, index, 3*time.Second)
	if err != nil || !cleaned {
		t.Fatalf("control: once the older snapshot ended the clean answered %t, %v; want true", cleaned, err)
	}
	if dead := deadRows(t, db); dead != 0 {
		t.Errorf("control: after the clean the partition counts %d dead rows, want none", dead)
	}
}

// TestACleanLeavesAPartitionAnotherProcessIsCleaning holds CleanMeaningVectorPartition to the
// advisory lock a process holds on a partition while it cleans it: with that lock held on another
// connection, the call answers false at once and runs no VACUUM. The control is the same call once
// the lock is released, which VACUUMs.
func TestACleanLeavesAPartitionAnotherProcessIsCleaning(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	index := labelGraph(t, db)
	other, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, `select pg_advisory_lock($1, $2::oid::int)`, meaningVectorCleanLock, int64(index.Graph.PartitionOID)); err != nil {
		t.Fatalf("take the partition's clean lock: %v", err)
	}
	started := time.Now()
	cleaned, err := db.CleanMeaningVectorPartition(ctx, index, time.Minute)
	if err != nil || cleaned {
		t.Fatalf("with the partition's clean lock held elsewhere the clean answered %t, %v; want false", cleaned, err)
	}
	if waited := time.Since(started); waited > 10*time.Second {
		t.Errorf("the clean answered after %s, want at once", waited)
	}
	if dead := deadRows(t, db); dead == 0 {
		t.Errorf("with the lock held elsewhere the partition counts no dead row, so a VACUUM ran")
	}
	if _, err := other.Exec(ctx, `select pg_advisory_unlock($1, $2::oid::int)`, meaningVectorCleanLock, int64(index.Graph.PartitionOID)); err != nil {
		t.Fatal(err)
	}
	cleaned, err = db.CleanMeaningVectorPartition(ctx, index, time.Minute)
	if err != nil || !cleaned {
		t.Fatalf("control: once the lock was released the clean answered %t, %v; want true", cleaned, err)
	}
	if dead := deadRows(t, db); dead != 0 {
		t.Errorf("control: after the clean the partition counts %d dead rows, want none", dead)
	}
}
