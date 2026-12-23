package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// A keyed request's display-tree store that makes the partition of its version leaves the
// request's Idempotency-Key unmarked. The store runs on a context of the request's, as
// storeTreesDetached runs it, while the handler still runs, and the partition is no part of the
// request's write: the ensure's transaction takes none of the request's commit steps
// (store.WithoutBeforeCommit). Were it to take markRequestKeyCommitted, the step would mark nothing
// as the ensure stands: it marks a transaction that holds a RowExclusiveLock on a table at its
// commit, and CREATE TABLE and ATTACH PARTITION release the RowExclusiveLocks they take on the
// catalog before the commit, keeping only ACCESS EXCLUSIVE on the new table and SHARE UPDATE
// EXCLUSIVE on text_trees (measured on PostgreSQL 18.6). A change that made the ensure mark the key
// would mark the key of a request that wrote nothing, and a repeat after a crash would then be
// answered KEY_COMMITTED with the write never made; this test fails then. The database is fresh, so
// no boot has made the partition of this build's version and the store makes it (the precondition
// and the partition read after the store check that it did). The control shows the step is live in
// this context: a transaction of it that writes a row marks the key.
func TestAKeyedStoreThatMakesItsVersionsPartitionLeavesTheKeyUnmarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const key = "partition-ensure-writes-nothing"
	if _, err := database.Pool.Exec(ctx, keyedBookkeepingSeed, key); err != nil {
		t.Fatalf("seed the key: %v", err)
	}
	var running atomic.Bool
	running.Store(true)
	keyed := store.WithBeforeCommit(ctx, markRequestKeyCommitted(requestKeyClaim{login: "alice", key: key, attempt: 1}, &running))
	version := pmdoc.DisplayTreeVersionNow()
	partition := fmt.Sprintf("text_trees_v%d", version)
	if attachedTextTreePartition(t, database, partition) {
		t.Fatalf("precondition: %s is attached before the store, so the store would make no partition", partition)
	}

	if err := texttrees.For(database).Store(keyed, pmdoc.DisplayLatest, "A text whose store makes its version's partition."); err != nil {
		t.Fatalf("store a display tree: %v", err)
	}
	if !attachedTextTreePartition(t, database, partition) {
		t.Fatalf("the store did not make %s: the ensure this test is about did not run", partition)
	}
	if committedAt(t, database, key) {
		t.Errorf("the store that made %s marked key %q committed, want it unmarked: the request wrote nothing", partition, key)
	}

	tx, err := database.Pool.Begin(keyed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('the control'), 0, $1, '\x7b7d')`, version); err != nil {
		t.Fatalf("control: write a row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("control: commit the write: %v", err)
	}
	if !committedAt(t, database, key) {
		t.Errorf("control: a transaction of the keyed context that wrote a row left key %q unmarked, want it committed", key)
	}
}

// attachedTextTreePartition reports whether name is an attached partition of text_trees, its detach
// not pending.
func attachedTextTreePartition(t *testing.T, database *store.Store, name string) bool {
	t.Helper()
	partitions, err := store.TextTreePartitions(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	for _, p := range partitions {
		if p.Name == name && !p.DetachPending {
			return true
		}
	}
	return false
}
