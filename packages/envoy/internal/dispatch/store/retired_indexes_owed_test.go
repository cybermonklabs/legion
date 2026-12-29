package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestEachIndexALandedMigrationDropsIsRetiredWithItsDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	rebuilds := RetiredIndexRebuildsForTest()
	dropped := 0
	for i, index := range retiredIndexes {
		if index.droppedBy == "" {
			continue
		}
		dropped++
		at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Name == index.droppedBy+".up.sql" })
		if at < 0 {
			t.Errorf("%s is retired as dropped by %s, which the embedded set does not hold", index.name, index.droppedBy)
			continue
		}
		built := slices.IndexFunc(set[:at], func(m pgmigrate.Migration) bool {
			build, ok := indexBuildOf(m)
			return ok && build.Index == index.name && build.Table == index.table
		})
		if built < 0 {
			t.Errorf("%s is retired as dropped by %s, and no marked build of it on %s comes before that migration", index.name, index.droppedBy, index.table)
			continue
		}
		for _, statement := range []string{set[built].SQL, rebuilds[i]} {
			if _, err := store.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("build %s by %q: %v", index.name, statement, err)
			}
			var got, want string
			if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1)), format($2, $3::text)`,
				index.qualified(index.name), index.definition, index.name).Scan(&got, &want); err != nil {
				t.Fatalf("read the definition of %s: %v", index.name, err)
			}
			if got != want {
				t.Errorf("%q builds %s as %q; want the retired definition %q", statement, index.name, got, want)
			}
			if _, err := store.Pool.Exec(ctx, "drop index "+pgx.Identifier{index.schema, index.name}.Sanitize()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if dropped != 4 {
		t.Errorf("retiredIndexes holds %d indexes a landed migration drops, want 4", dropped)
	}
}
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
