//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWorkerClearsSearchFirstTriesThatItsRankingNoLongerBuilds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	otherTaskExec(t, database, "drop extension pg_textsearch cascade")
	otherTaskExec(t, database, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values
		(0, 'public', 'search_items', 'search_items_bm25_comment', now()),
		(0, 'public', 'search_items', 'search_items_kind_written_at', now()) on conflict do nothing`)
	database.ranking.Store(&SearchRanking{ranker: RankerBuiltin})
	if err := database.ClearSearchIndexFirstTries(ctx); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, database, "search_items_bm25_comment")
	requireNoFirstTry(t, database, "search_items_kind_written_at")
}

func TestAMissingVectorPartitionLosesItsFirstTry(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openLabelTestStore(t)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	otherTaskExec(t, database, "update meaning_vectors_fill set done = true, paused = false, requires_backup = false")
	free := holdKey(t, database, OwedIndexLockKey, false)
	defer free()
	if _, err := database.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); !errors.Is(err, ErrIndexBuildDeferred) {
		t.Fatal(err)
	}
	graph := MeaningGraphName("meaning_vectors_p_labl", MeaningGraphKinds[0].Key)
	firstTryRow(t, database, graph)
	otherTaskExec(t, database, "drop table meaning_vectors_p_labl")
	if _, err := database.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, database, graph)
}

func TestALimitedSearchPassKeepsOtherRequiredFirstTries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	otherTaskExec(t, database, "drop index search_items_kind_written_at, search_items_bm25_comment")
	free := holdKey(t, database, SearchIndexLockKey, false)
	defer free()
	if _, err := database.BuildSearchIndexes(ctx); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatal(err)
	}
	before := firstTryRow(t, database, "search_items_bm25_comment")
	if _, err := database.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, "search_items_kind_written_at")}); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatal(err)
	}
	if after := firstTryRow(t, database, "search_items_bm25_comment"); !after.since.Equal(before.since) {
		t.Fatalf("another index's pass changed the first try from %s to %s", before.since, after.since)
	}
}
