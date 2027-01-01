//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheRetiredGraphsDefinitionIsTheOneMigration0072Builds(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "on the head template")
	checkDefinition := func(index retiredIndex, name, definition string) {
		t.Helper()
		qualified := index.qualified(name)
		var built, want string
		if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1)), format($2, $3::text)`,
			qualified, definition, name).Scan(&built, &want); err != nil {
			t.Fatalf("read the definition of %s: %v", qualified, err)
		}
		if built != want {
			t.Fatalf("pg_get_indexdef reads %s as %q; want %q", qualified, built, want)
		}
	}
	const builtByNoMigration = "search_items_bm25_message"
	standing := slices.DeleteFunc(slices.Clone(retiredIndexes), func(index retiredIndex) bool {
		return index.droppedBy != "" || index.name == builtByNoMigration
	})
	for _, index := range standing {
		checkDefinition(index, index.name, index.definition)
		if index.replacement != "" {
			checkDefinition(index, index.replacement, index.replacementDefinition)
		}
	}
	for _, index := range standing {
		if _, err := store.Pool.Exec(ctx, "drop index "+pgx.Identifier{index.schema, index.name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range RetiredIndexRebuildsForTest() {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	for _, index := range retiredIndexes {
		if !slices.Contains(messageTables, index.table) {
			checkDefinition(index, index.name, index.definition)
		}
	}
}

// Each index a landed migration drops is retired with that migration as its reason, and its
// definition is the one its marked build gives it: for each entry of retiredIndexes with a
// droppedBy, the embedded set holds that migration and the marked build of the index before it, and
// on a migrated database, where the index is gone, or on one that still has the table which that migration
// drops, the marked build's own statement makes an index
// whose pg_get_indexdef is the entry's definition, as does the entry's rebuild
// (RetiredIndexRebuildsForTest). The control is an entry whose definition differs from its build's.
func TestEachIndexALandedMigrationDropsIsRetiredWithItsDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrated, withMessageTables := openTestStore(t), openEmptyTestStore(t)
	if err := withMessageTables.migrateThrough(ctx, migrationFiles, 20270101190002); err != nil {
		t.Fatal(err)
	}
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	dropped := 0
	for _, index := range retiredIndexes {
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
		store := migrated
		if slices.Contains(messageTables, index.table) {
			store = withMessageTables
			if _, err := store.Pool.Exec(ctx, "drop index "+pgx.Identifier{index.schema, index.name}.Sanitize()); err != nil {
				t.Fatal(err)
			}
		}
		for _, statement := range []string{set[built].SQL, index.rebuild()} {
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
	if dropped != 7 {
		t.Errorf("retiredIndexes holds %d indexes a landed migration drops, want 7", dropped)
	}
}

func TestRetireIndexesDropsTheGraphMigration0072BuiltAndKeepsThePerKindGraphs(t *testing.T) {
	t.Parallel()
	t.Run("successful retirement", func(t *testing.T) {
		store := openTestStore(t)
		ctx := t.Context()
		wantDropped := withOtherRetiredIndexes(retiredGraph)
		covering := []string{"public.user_threads_unread_covering", "public.user_threads_dismissed_covering", "public.issues_rank_list_order"}
		checkNarrowIndexes := func(wantNarrow bool) {
			t.Helper()
			for _, name := range otherRetiredIndexes {
				requireIndexState(t, store, name, wantNarrow, wantNarrow)
			}
			for _, name := range covering {
				requireIndexState(t, store, name, true, true)
			}
		}
		requireRetiredGraphStands(t, store, "before the retirement")
		before := embeddingsIndexes(t, store)
		checkNarrowIndexes(true)
		dropped, err := store.RetireIndexes(ctx)
		if err != nil {
			t.Fatalf("RetireIndexes: %v", err)
		}
		checkNarrowIndexes(false)
		if !slices.Equal(dropped, wantDropped) {
			t.Fatalf("RetireIndexes dropped %q; want %q", dropped, wantDropped)
		}
		requireOnlyPerKindGraphs(t, store, before, nil, "after the retirement")
		for _, name := range dropped {
			if !IndexRetired(name) {
				t.Errorf("IndexRetired(%q) = false after retirement dropped it", name)
			}
		}
		holder := connectForTest(t, ctx, store)
		if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", IndexRetirementLockKey); err != nil {
			t.Fatal(err)
		}
		again, err := store.RetireIndexes(ctx)
		if err != nil || len(again) != 0 {
			t.Fatalf("RetireIndexes once nothing is owed, while another session holds its key, answered %q, %v; want nothing and no error", again, err)
		}
		checkNarrowIndexes(false)
		requireOnlyPerKindGraphs(t, store, before, nil, "after the second retirement")
	})

	type injectedReplacement uint8
	const (
		missingReplacement injectedReplacement = iota
		invalidReplacement
		wrongReplacementDefinition
	)

	for _, pair := range []struct {
		name, table, otherKey, narrow, replacement, otherNarrow, otherReplacement string
		dropped, retryDrops                                                       []string
	}{
		{"unread", "user_threads", "thread_id", "public.user_threads_unread", "user_threads_unread_covering", "public.user_threads_dismissed", "public.user_threads_dismissed_covering",
			[]string{retiredGraph, "public.embeddings_cosine_message_block"}, otherRetiredIndexes[1:]},
		{"dismissed", "user_threads", "thread_id", "public.user_threads_dismissed", "user_threads_dismissed_covering", "public.user_threads_unread", "public.user_threads_unread_covering",
			[]string{retiredGraph, "public.embeddings_cosine_message_block", "public.user_threads_unread"}, []string{"public.user_threads_dismissed", "public.issues_rank_order"}},
		{"rank", "issues", "key", "public.issues_rank_order", "issues_rank_list_order", "public.user_threads_dismissed", "public.user_threads_dismissed_covering",
			[]string{retiredGraph, "public.embeddings_cosine_message_block", "public.user_threads_unread", "public.user_threads_dismissed"}, []string{"public.issues_rank_order"}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			for _, failure := range []struct {
				name    string
				state   injectedReplacement
				atCheck bool
			}{
				{name: "missing covering index", state: missingReplacement},
				{name: "covering index becomes invalid at the last check", state: invalidReplacement, atCheck: true},
				{name: "covering index has the wrong definition", state: wrongReplacementDefinition},
				{name: "covering index changes definition at the last check", state: wrongReplacementDefinition, atCheck: true},
			} {
				t.Run(failure.name, func(t *testing.T) {
					t.Parallel()
					store := openTestStore(t)
					ctx := t.Context()
					covering := "public." + pair.replacement
					wantPresent := failure.state != missingReplacement
					wantReadable := failure.state == wrongReplacementDefinition
					requireIndexState(t, store, covering, true, true)
					var definition string
					if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1))`, covering).Scan(&definition); err != nil {
						t.Fatal(err)
					}
					build := strings.Replace(definition, "CREATE INDEX ", "CREATE INDEX CONCURRENTLY ", 1)
					drop := func() {
						t.Helper()
						if _, err := store.Pool.Exec(ctx, "drop index "+covering); err != nil {
							t.Fatal(err)
						}
					}
					change := func() {
						t.Helper()
						drop()
						switch failure.state {
						case wrongReplacementDefinition:
							if _, err := store.Pool.Exec(ctx, "create index "+pgx.Identifier{pair.replacement}.Sanitize()+" on public."+pair.table+" ("+pair.otherKey+")"); err != nil {
								t.Fatal(err)
							}
						case invalidReplacement:
							failUnderLockTimeout(t, store, "lock table "+pair.table+" in row exclusive mode", build)
						}
						requireIndexState(t, store, covering, wantPresent, wantReadable)
					}
					if !failure.atCheck {
						change()
					}
					checks := 0
					store.retirementHooks.beforeCheck = func(_ context.Context, name string) {
						if name != pair.narrow {
							return
						}
						checks++
						if failure.atCheck {
							change()
						}
					}

					dropped, err := store.RetireIndexes(ctx)
					if !errors.Is(err, ErrIndexRetirementDeferred) || !strings.Contains(err.Error(), covering) ||
						!slices.Equal(dropped, pair.dropped) {
						t.Fatalf("RetireIndexes dropped %q, error %v; want %q and a deferral naming %s", dropped, err, pair.dropped, covering)
					}
					wantChecks := 0
					if failure.atCheck {
						wantChecks = 1
					}
					if checks != wantChecks {
						t.Fatalf("checks on the drop session: got %d, want %d", checks, wantChecks)
					}
					requireIndexState(t, store, pair.narrow, true, true)
					otherStillStands := !slices.Contains(pair.dropped, pair.otherNarrow)
					requireIndexState(t, store, pair.otherNarrow, otherStillStands, otherStillStands)
					requireIndexState(t, store, pair.otherReplacement, true, true)
					requireIndexState(t, store, covering, wantPresent, wantReadable)

					store.retirementHooks.beforeCheck = nil
					if wantPresent {
						drop()
					}
					if _, err := store.Pool.Exec(ctx, build); err != nil {
						t.Fatalf("rebuild %s: %v", covering, err)
					}
					requireIndexState(t, store, covering, true, true)
					if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, pair.retryDrops) {
						t.Fatalf("RetireIndexes after the rebuild dropped %q, error %v; want %q and no error", dropped, err, pair.retryDrops)
					}
					for _, name := range otherRetiredIndexes {
						requireIndexState(t, store, name, false, false)
					}
					requireIndexState(t, store, covering, true, true)
				})
			}
		})
	}
}

func TestRetireIndexesReadsTheBuildsAgainBeforeEachDrop(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	if _, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found {
		t.Fatal("the failed build left no embeddings_cosine_ccnew, so the test has no second drop")
	}
	var build *heldBuild
	store.retirementHooks.afterDrop = func(ctx context.Context, gone string) {
		if gone != retiredGraph || build != nil {
			return
		}
		build = holdABuild(t, ctx, store, "started between the drops")
	}
	store.locking.IndexBuildTimeout = 2 * time.Second
	dropped, err := store.RetireIndexes(ctx)
	if build == nil {
		t.Fatalf("RetireIndexes answered %q, %v without dropping the graph first, so no build started between the drops", dropped, err)
	}
	build.requireDeferredAtOnce(t, dropped, err, []string{retiredGraph}, store.locking.IndexBuildTimeout, "embeddings_cosine_ccnew")
	if _, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found {
		t.Fatal("the leftover is gone while the build runs; want it left for a later try")
	}
	build.release(t, ctx, store)
	store.locking.IndexBuildTimeout = 0
	want := withOtherRetiredIndexes("public.embeddings_cosine_ccnew")
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want %q", dropped, err, want)
	}
}

func TestRetireIndexesPicksEachDropFromAFreshReadOfTheCatalog(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	if leftover, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found || leftover.valid {
		t.Fatalf("the failed build left embeddings_cosine_ccnew %+v (found %t); want a leftover that is not valid", leftover, found)
	}
	changed := false
	store.retirementHooks.afterDrop = func(ctx context.Context, gone string) {
		if gone != retiredGraph || changed {
			return
		}
		changed = true
		if _, err := store.Pool.Exec(ctx, "drop index embeddings_cosine_ccnew"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Pool.Exec(ctx, "create index embeddings_cosine_ccnew on embeddings "+graph); err != nil {
			t.Fatal(err)
		}
		failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccold on embeddings "+graph)
	}
	dropped, err := store.RetireIndexes(ctx)
	if !changed {
		t.Fatalf("RetireIndexes answered %q, %v without dropping the graph first, so the catalog never changed between its drops", dropped, err)
	}
	if want := withOtherRetiredIndexes(retiredGraph, "public.embeddings_cosine_ccold"); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes with the catalog changed between its drops answered %q, %v; want %q", dropped, err, want)
	}
	indexes := embeddingsIndexes(t, store)
	if rebuilt, found := indexes["embeddings_cosine_ccnew"]; !found || !rebuilt.valid {
		t.Fatalf("after the retirement embeddings_cosine_ccnew is %+v (found %t); want the valid index the rebuild finished, standing", rebuilt, found)
	}
	if _, found := indexes["embeddings_cosine_ccold"]; found {
		t.Fatalf("after the retirement the indexes of embeddings are %+v; want the leftover left between the drops gone", indexes)
	}
}

func TestRetireIndexesDefersALeftoverThatStandsAgainAfterItsDrop(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	remade := false
	store.retirementHooks.afterDrop = func(ctx context.Context, gone string) {
		if gone != "public.embeddings_cosine_ccnew" || remade {
			return
		}
		remade = true
		failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode", "create index concurrently embeddings_cosine_ccnew on embeddings "+graph)
	}
	dropped, err := store.RetireIndexes(ctx)
	if !remade {
		t.Fatalf("RetireIndexes answered %q, %v without dropping the leftover, so nothing made it again", dropped, err)
	}
	if want := []string{retiredGraph, "public.embeddings_cosine_ccnew"}; !errors.Is(err, ErrIndexRetirementDeferred) || !slices.Equal(dropped, want) ||
		!strings.Contains(err.Error(), "public.embeddings_cosine_ccnew") {
		t.Fatalf("RetireIndexes with its leftover made again answered %q, %v; want %q and ErrIndexRetirementDeferred naming public.embeddings_cosine_ccnew", dropped, err, want)
	}
	if _, found := embeddingsIndexes(t, store)["embeddings_cosine_ccnew"]; !found {
		t.Fatal("the leftover made again is gone; want it left for the next call")
	}
	store.retirementHooks.afterDrop = nil
	want := withOtherRetiredIndexes("public.embeddings_cosine_ccnew")
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("the next RetireIndexes answered %q, %v; want %q", dropped, err, want)
	}
}

func TestRetireIndexesChecksForBuildsOnTheDropsSessionJustBeforeTheDrop(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	var build *heldBuild
	store.retirementHooks.beforeCheck = func(ctx context.Context, index string) {
		if index != retiredGraph || build != nil {
			return
		}
		build = holdABuild(t, ctx, store, "started during the drop's setup")
	}
	store.locking.IndexBuildTimeout = 2 * time.Second
	dropped, err := store.RetireIndexes(ctx)
	if build == nil {
		t.Fatalf("RetireIndexes answered %q, %v without reaching its drop's last check, so no build started during the setup", dropped, err)
	}
	build.requireDeferredAtOnce(t, dropped, err, nil, store.locking.IndexBuildTimeout, retiredGraph)
	requireRetiredGraphStands(t, store, "while the build runs")
	build.release(t, ctx, store)
	store.retirementHooks.beforeCheck = nil
	store.locking.IndexBuildTimeout = 0
	want := withOtherRetiredIndexes(retiredGraph)
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the build was cancelled answered %q, %v; want %q", dropped, err, want)
	}
}

func TestRetireIndexesSkipsAnIndexItsLastCheckFindsNoLongerOwed(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "before the retirement")
	const graph = "using hnsw (embedding vector_cosine_ops) where embedding is not null"
	failUnderLockTimeout(t, store, "lock table embeddings in row exclusive mode",
		"create index concurrently embeddings_cosine_ccnew on embeddings "+graph,
		"create index concurrently embeddings_cosine_ccold on embeddings "+graph)
	finished := false
	store.retirementHooks.beforeCheck = func(ctx context.Context, index string) {
		if index != "public.embeddings_cosine_ccnew" || finished {
			return
		}
		finished = true
		if _, err := store.Pool.Exec(ctx, "drop index embeddings_cosine_ccnew"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Pool.Exec(ctx, "create index embeddings_cosine_ccnew on embeddings "+graph); err != nil {
			t.Fatal(err)
		}
	}
	dropped, err := store.RetireIndexes(ctx)
	if !finished {
		t.Fatalf("RetireIndexes answered %q, %v without reaching the leftover's last check", dropped, err)
	}
	if want := withOtherRetiredIndexes(retiredGraph, "public.embeddings_cosine_ccold"); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes with a leftover finished before its drop answered %q, %v; want %q and no error", dropped, err, want)
	}
	indexes := embeddingsIndexes(t, store)
	if rebuilt, found := indexes["embeddings_cosine_ccnew"]; !found || !rebuilt.valid {
		t.Fatalf("after the retirement embeddings_cosine_ccnew is %+v (found %t); want the valid index standing", rebuilt, found)
	}
	if _, found := indexes["embeddings_cosine_ccold"]; found {
		t.Fatalf("after the retirement the indexes of embeddings are %+v; want the other leftover gone", indexes)
	}
}

func requireIndexState(t *testing.T, store *Store, name string, wantPresent, wantReadable bool) {
	t.Helper()
	var present, valid, readyAndLive bool
	if err := store.Pool.QueryRow(t.Context(), `select count(*) = 1,
		coalesce(bool_and(indisvalid), false), coalesce(bool_and(indisready and indislive), false)
		from pg_index where indexrelid = to_regclass($1)`,
		name).Scan(&present, &valid, &readyAndLive); err != nil {
		t.Fatalf("read index %s: %v", name, err)
	}
	if present != wantPresent || valid != wantReadable || wantReadable && !readyAndLive {
		t.Fatalf("%s: present=%t, valid=%t, ready and live=%t; want present=%t and valid=%t, with a valid index ready and live",
			name, present, valid, readyAndLive, wantPresent, wantReadable)
	}
}
