//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A search build takes the meaning vector index build's key (MVECIDXB) and the index retirement's
// key (IndexRetirementLockKey) on its session before its first build and holds them until it ends,
// so a meaning vector build or a retirement of a process of the release before this one, which reads
// no search key, finds its own key held and queues no statement whose snapshot the search build's
// last wait would wait for. It frees each with pg_advisory_unlock before it frees its own key and
// closes its session: a close frees a key only once Postgres has ended the backend, which pgx's Close
// does not wait for, so a retirement that follows in the same process, as storetest's template build
// runs one, would find the key held. With the search build of search_items_kind_written_at held in
// its read right before its statement (pgmigrate.ExecOptions.Before), another session's
// pg_try_advisory_lock of each key answers false; with it held at the unlock of its own key, its
// session still open, each answers true. The controls are a search build that reads those keys
// rather than taking them, beside which the first try answers true, and one that frees them by its
// close alone, beside which the second answers false.
func TestASearchBuildHoldsTheMeaningVectorAndRetirementKeysUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	if _, err := database.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	partialReads := 0
	building := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		if !strings.Contains(data.SQL, partialIndexBuildsSQL) {
			return false
		}
		partialReads++
		return partialReads == 2
	})
	freeingOwn := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		unlock, _ := searchIndexBuildKey.lock.Unlock().SQL()
		return data.SQL == unlock && slices.Contains(data.Args, any(int64(SearchIndexLockKey)))
	})
	store := owedStoreAtBoundary(t, database, multitracer.New(building, freeingOwn))
	defer building.open()
	defer freeingOwn.open()
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := store.BuildSearchIndexes(ctx)
		answered <- searchBuildAnswer{built, err}
	}()
	testwait.Receive(t, "the search build's read right before its statement", building.arrived)
	tryer := connectForTest(t, ctx, database)
	keys := []indexBuildKey{meaningVectorsIndexBuildKey, indexRetirementKey}
	for _, key := range keys {
		if keyFree(t, tryer, key.number()) {
			t.Errorf("another session took %s beside the search build held right before its statement; want the build to hold it", key.name)
		}
	}
	building.open()
	testwait.Receive(t, "the search build's unlock of its own key", freeingOwn.arrived)
	for _, key := range keys {
		if !keyFree(t, tryer, key.number()) {
			t.Errorf("another session could not take %s beside the search build held at the unlock of its own key; want the build to have freed it on its open session", key.name)
		}
	}
	freeingOwn.open()
	if got := testwait.Receive(t, "the search build", answered); got.err != nil || !slices.Equal(got.built, []SearchIndexBuildResult{{Name: "search_items_kind_written_at", Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the search build answered %+v, %v; want search_items_kind_written_at built", got.built, got.err)
	}
}

type searchBuildAnswer struct {
	built []SearchIndexBuildResult
	err   error
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the builds' lines.
func TestABM25BuildLogsTheRepackForRowsThatCameAfterAnEarlierBuildOfItsPass(t *testing.T) {
	store := withoutSearchIndexes(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	const empty, filled = "search_items_bm25_ask", "search_items_bm25_comment"
	store.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
		if strings.Contains(statement, empty) {
			commentBM25Index(t, store)
		}
		return nil
	}
	built, err := store.buildSearchIndexes(context.Background(), []SearchIndex{searchIndexNamed(t, empty), searchIndexNamed(t, filled)})
	if err != nil || len(built) != 2 {
		t.Fatalf("the pass answered %+v, %v; want both indexes built", built, err)
	}
	if named := loggedAttr(t, oneLine(t, records, searchIndexBM25RepackLine), "index").String(); named != filled {
		t.Errorf("the repack line names %q, want %q, the one index built over rows", named, filled)
	}
}
