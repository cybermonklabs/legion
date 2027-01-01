//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func TestAKeyedStoreThatMakesItsVersionsPartitionLeavesTheKeyUnmarked(t *testing.T) {
	t.Parallel()
	version := pmdoc.DisplayTreeVersionNow()
	partition := fmt.Sprintf("text_trees_v%d", version)
	for name, leftover := range map[string]string{
		"no table has the partition's name":         "",
		"a table that is no partition has its name": `create table public.` + partition + ` (like public.text_trees including all)`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			const key = "partition-ensure-writes-nothing"
			apitest.SeedExec(t, database, "the key", apitest.KeyedBookkeepingSeed, key)
			var running atomic.Bool
			running.Store(true)
			keyed := store.WithBeforeCommit(ctx, requestkit.MarkRequestKeyCommittedForTest(testserver.ReadSeededRequestKeyClaim(t, database, "alice", key, 1), &running, func() string { return "" }))
			storetest.DropTextTreePartition(t, database, version)
			if leftover != "" {
				apitest.SeedExec(t, database, "a table that holds the partition's name", leftover)
			}

			if err := texttrees.For(database).Store(keyed, pmdoc.DisplayLatest, "A text whose store makes its version's partition."); err != nil {
				t.Fatalf("store a display tree: %v", err)
			}
			if !attachedTextTreePartition(t, database, partition) {
				t.Fatalf("the store did not make %s: the ensure this test is about did not run", partition)
			}
			if apitest.CommittedAt(t, database, key) {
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
			if !apitest.CommittedAt(t, database, key) {
				t.Errorf("control: a transaction of the keyed context that wrote a row left key %q unmarked, want it committed", key)
			}
		})
	}
}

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
