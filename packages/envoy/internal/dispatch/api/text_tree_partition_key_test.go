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
// request's Idempotency-Key unmarked. The store runs as storeTreesDetached runs it, on a context
// detached from the request's write attempt (detachedFrom), and markRequestKeyCommitted marks only
// a transaction of an attempt. The partition ensure's CREATE TABLE and ATTACH PARTITION are writes
// in its transaction's record, so the same store on the attempt's own context marks the key (the
// second control): a change that ran the store on the request's attempt would mark the key of a
// request that wrote nothing, and a repeat after a crash would then be answered KEY_COMMITTED with
// the write never made; this test fails then. Each database is fresh, so no boot has made the
// partition of this build's version and the store makes it (the precondition and the partition
// read after the store check that it did). The first control shows the step is live on the
// attempt's context: a transaction of it that writes a row marks the key.
func TestAKeyedStoreThatMakesItsVersionsPartitionLeavesTheKeyUnmarked(t *testing.T) {
	t.Parallel()
	const key = "partition-ensure-writes-nothing"
	const text = "A text whose store makes its version's partition."
	version := pmdoc.DisplayTreeVersionNow()
	partition := fmt.Sprintf("text_trees_v%d", version)
	keyedRequest := func(t *testing.T) (*store.Store, context.Context) {
		t.Helper()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(t.Context(), keyedBookkeepingSeed, key); err != nil {
			t.Fatalf("seed the key: %v", err)
		}
		if attachedTextTreePartition(t, database, partition) {
			t.Fatalf("precondition: %s is attached before the store, so the store would make no partition", partition)
		}
		var running atomic.Bool
		running.Store(true)
		request, _ := store.WithAttempt(t.Context())
		return database, store.WithBeforeCommit(request, markRequestKeyCommitted(requestKeyClaim{login: "alice", key: key, attempt: 1}, &running))
	}

	database, keyed := keyedRequest(t)
	served := directServer(Deps{Store: database})
	var stored error
	served.storeTreesDetached(keyed, func(ctx context.Context, table texttrees.Table) error {
		stored = table.Store(ctx, pmdoc.DisplayLatest, text)
		return stored
	})
	served.detached.Wait()
	if stored != nil {
		t.Fatalf("store a display tree: %v", stored)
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
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(keyed, `insert into text_trees (sum, mode, version, tree) values (sha256('the control'), 0, $1, '\x7b7d')`, version); err != nil {
		t.Fatalf("control: write a row: %v", err)
	}
	if err := tx.Commit(keyed); err != nil {
		t.Fatalf("control: commit the write: %v", err)
	}
	if !committedAt(t, database, key) {
		t.Errorf("control: a transaction of the attempt's context that wrote a row left key %q unmarked, want it committed", key)
	}

	attached, onAttempt := keyedRequest(t)
	if err := texttrees.For(attached).Store(onAttempt, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("second control: store a display tree on the attempt's context: %v", err)
	}
	if !attachedTextTreePartition(t, attached, partition) {
		t.Fatalf("second control: the store did not make %s", partition)
	}
	if !committedAt(t, attached, key) {
		t.Errorf("second control: the store that made %s on the attempt's own context left key %q unmarked, want it committed", partition, key)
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
