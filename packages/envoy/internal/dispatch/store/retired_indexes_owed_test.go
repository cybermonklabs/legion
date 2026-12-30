package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestASearchBuildDefersToARetirementsQueuedDrop(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	requireRetiredGraphStands(t, store, "before the retirement")
	commit := lockTable(t, store, "embeddings", "share update exclusive")
	type answer struct {
		dropped []string
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		dropped, err := store.RetireIndexes(ctx)
		answered <- answer{dropped, err}
	}()
	testwait.UntilBeforeAnswer(t, "the retirement's drop of embeddings_cosine to queue behind H", "RetireIndexes", answered, func() (struct{}, bool) {
		var queued bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and query like 'drop index concurrently%embeddings_cosine%' and `+lockwaittest.Waiting+`)`).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	requireTheSearchBuildDefers(t, ctx, store, "IndexRetirementLockKey")
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got, want := testwait.Receive(t, "the retirement's drop of embeddings_cosine", answered), withNarrowInboxIndexes(retiredGraph); got.err != nil || !slices.Equal(got.dropped, want) {
		t.Fatalf("the retirement once H committed answered %q, %v; want %q", got.dropped, got.err, want)
	}
	requireTheSearchBuildBuilds(t, ctx, store)
}
func TestRetireIndexesDefersWhileAnEarlierReleasesSearchBuildHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	graph := requireRetiredGraphStands(t, store, "before the retirement")
	finish := queueABuildUnderKey(t, ctx, store, SearchIndexLockKey, "search_items", searchIndexNamed(t, "search_items_kind_written_at").Statement)
	dropped, err := store.RetireIndexes(ctx)
	if !errors.Is(err, ErrIndexRetirementDeferred) || !strings.Contains(err.Error(), "SearchIndexLockKey") || len(dropped) != 0 {
		t.Fatalf("RetireIndexes beside the queued search build answered %q, %v; want nothing dropped and ErrIndexRetirementDeferred naming SearchIndexLockKey", dropped, err)
	}
	t.Logf("the deferral: %v", err)
	if still := requireRetiredGraphStands(t, store, "after the deferred retirement"); still != graph {
		t.Fatalf("after the deferred retirement the graph is %+v; want it as it was, %+v", still, graph)
	}
	finish()
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, withNarrowInboxIndexes(retiredGraph)) {
		t.Fatalf("RetireIndexes once the search build ended answered %q, %v; want %q", dropped, err, withNarrowInboxIndexes(retiredGraph))
	}
}
