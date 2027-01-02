//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	var standing []retiredIndex
	for _, index := range retiredIndexes {
		var stands bool
		if err := store.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, index.qualified(index.name)).Scan(&stands); err != nil {
			t.Fatal(err)
		}
		if stands {
			standing = append(standing, index)
		}
	}
	for _, index := range standing {
		checkDefinition(index, index.name, index.definition)
		if index.replacement != "" {
			checkDefinition(index, index.replacement, index.replacementDefinition)
		}
		if index.unique() && !strings.HasPrefix(index.replacementDefinition, "CREATE UNIQUE ") {
			t.Errorf("%s is unique and names no unique replacement, so its retirement ends its rule", index.name)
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
		checkDefinition(index, index.name, index.definition)
	}
}

func TestRetireIndexesDropsTheGraphMigration0072BuiltAndKeepsThePerKindGraphs(t *testing.T) {
	t.Parallel()
	t.Run("successful retirement", func(t *testing.T) {
		store := openTestStore(t)
		ctx := t.Context()
		wantDropped := withReplacedIndexes(retiredGraph)
		replacements := []string{"public.user_threads_unread_covering", "public.user_threads_dismissed_covering", "public.issues_rank_list_order", "public.comments_artifact_created", "public.user_threads_login_thread_in_project", "public.graph_tuples_repeat_key"}
		checkReplacedIndexes := func(wantReplaced bool) {
			t.Helper()
			for _, name := range withReplacedIndexes() {
				requireIndexState(t, store, name, wantReplaced, wantReplaced)
			}
			for _, name := range replacements {
				requireIndexState(t, store, name, true, true)
			}
		}
		requireRetiredGraphStands(t, store, "before the retirement")
		before := embeddingsIndexes(t, store)
		checkReplacedIndexes(true)
		dropped, err := store.RetireIndexes(ctx)
		if err != nil {
			t.Fatalf("RetireIndexes: %v", err)
		}
		checkReplacedIndexes(false)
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
		checkReplacedIndexes(false)
		requireOnlyPerKindGraphs(t, store, before, nil, "after the second retirement")
	})

	type injectedReplacement uint8
	const (
		missingReplacement injectedReplacement = iota
		invalidReplacement
		wrongReplacementDefinition
	)

	allBut := func(kept ...string) []string {
		return slices.DeleteFunc(withReplacedIndexes(retiredGraph), func(name string) bool { return slices.Contains(kept, name) })
	}
	threadMarkIndexes := []string{"public.user_threads_login_thread_project", "public.user_threads_login_thread_part"}
	for _, pair := range []struct {
		name, table, replaced, replacement, other, otherReplacement, wrongKey string
		dropped, retryDrops                                                   []string
	}{
		{"unread", "user_threads", "public.user_threads_unread", "user_threads_unread_covering", "public.user_threads_dismissed", "public.user_threads_dismissed_covering", "thread_id",
			allBut("public.user_threads_unread"), []string{"public.user_threads_unread"}},
		{"dismissed", "user_threads", "public.user_threads_dismissed", "user_threads_dismissed_covering", "public.user_threads_unread", "public.user_threads_unread_covering", "thread_id",
			allBut("public.user_threads_dismissed"), []string{"public.user_threads_dismissed"}},
		{"rank", "issues", "public.issues_rank_order", "issues_rank_list_order", "public.user_threads_dismissed", "public.user_threads_dismissed_covering", "key",
			allBut("public.issues_rank_order"), []string{"public.issues_rank_order"}},
		{"comments of a document", "comments", "public.comments_artifact_id", "comments_artifact_created", "public.issues_rank_order", "public.issues_rank_list_order", "created_at",
			allBut("public.comments_artifact_id"), []string{"public.comments_artifact_id"}},
		{"marks of a thread", "user_threads", "public.user_threads_login_thread_project", "user_threads_login_thread_in_project", "public.comments_artifact_id", "public.comments_artifact_created", "thread_id",
			allBut(threadMarkIndexes...), threadMarkIndexes},
		{"marks of a thread with the time of the read", "user_threads", "public.user_threads_login_thread_part", "user_threads_login_thread_in_project", "public.user_threads_login_thread_project", "public.comments_artifact_created", "thread_id",
			allBut("public.user_threads_login_thread_part"), []string{"public.user_threads_login_thread_part"}},
		{"once", "graph_tuples", "public.graph_tuples_once", "graph_tuples_repeat_key", "public.graph_tuples_value_once", "public.user_threads_unread_covering", "source_event, seq",
			slices.Concat([]string{retiredGraph}, narrowIndexes), repeatKeyIndexes},
		{"value once", "graph_tuples", "public.graph_tuples_value_once", "graph_tuples_repeat_key", "public.graph_tuples_once", "public.user_threads_unread_covering", "source_event, seq",
			allBut("public.graph_tuples_value_once"), []string{"public.graph_tuples_value_once"}},
	} {
		for _, failure := range []struct {
			name    string
			state   injectedReplacement
			atCheck bool
		}{
			{name: "missing replacement", state: missingReplacement},
			{name: "replacement becomes invalid at the last check", state: invalidReplacement, atCheck: true},
			{name: "replacement has the wrong definition", state: wrongReplacementDefinition},
			{name: "replacement changes definition at the last check", state: wrongReplacementDefinition, atCheck: true},
		} {
			if slices.Contains([]string{"value once", "marks of a thread with the time of the read"}, pair.name) && !failure.atCheck {
				continue
			}
			t.Run(pair.name+"/"+failure.name, func(t *testing.T) {
				t.Parallel()
				store := openTestStore(t)
				ctx := t.Context()
				replacement := "public." + pair.replacement
				wantPresent := failure.state != missingReplacement
				wantReadable := failure.state == wrongReplacementDefinition
				requireIndexState(t, store, replacement, true, true)
				var definition string
				if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1))`, replacement).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Pool.Exec(ctx, "delete from index_build_declarations where index_name = $1", pair.replacement); err != nil {
					t.Fatal(err)
				}
				build := strings.Replace(definition, "INDEX ", "INDEX CONCURRENTLY ", 1)
				drop := func() {
					t.Helper()
					if _, err := store.Pool.Exec(ctx, "drop index "+replacement); err != nil {
						t.Fatal(err)
					}
				}
				change := func() {
					t.Helper()
					drop()
					switch failure.state {
					case wrongReplacementDefinition:
						if _, err := store.Pool.Exec(ctx, "create index "+pgx.Identifier{pair.replacement}.Sanitize()+" on public."+pair.table+" ("+pair.wrongKey+")"); err != nil {
							t.Fatal(err)
						}
					case invalidReplacement:
						failUnderLockTimeout(t, store, "lock table "+pair.table+" in row exclusive mode", build)
					}
					requireIndexState(t, store, replacement, wantPresent, wantReadable)
				}
				if !failure.atCheck {
					change()
				}
				checks := 0
				store.retirementHooks.beforeCheck = func(_ context.Context, name string) {
					if name != pair.replaced {
						return
					}
					checks++
					if failure.atCheck {
						change()
					}
				}

				dropped, err := store.RetireIndexes(ctx)
				if !errors.Is(err, ErrIndexRetirementDeferred) || errors.Is(err, ErrIndexRetirementBehindBuild) || !strings.Contains(err.Error(), replacement) ||
					!slices.Equal(dropped, pair.dropped) {
					t.Fatalf("RetireIndexes dropped %q, error %v; want %q and a deferral naming %s that no build ends", dropped, err, pair.dropped, replacement)
				}
				wantChecks := 0
				if failure.atCheck {
					wantChecks = 1
				}
				if checks != wantChecks {
					t.Fatalf("checks on the drop session: got %d, want %d", checks, wantChecks)
				}
				requireIndexState(t, store, pair.replaced, true, true)
				otherStillStands := !slices.Contains(pair.dropped, pair.other)
				requireIndexState(t, store, pair.other, otherStillStands, otherStillStands)
				requireIndexState(t, store, pair.otherReplacement, true, true)
				requireIndexState(t, store, replacement, wantPresent, wantReadable)

				store.retirementHooks.beforeCheck = nil
				if wantPresent {
					drop()
				}
				if _, err := store.Pool.Exec(ctx, build); err != nil {
					t.Fatalf("rebuild %s: %v", replacement, err)
				}
				requireIndexState(t, store, replacement, true, true)
				if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, pair.retryDrops) {
					t.Fatalf("RetireIndexes after the rebuild dropped %q, error %v; want %q and no error", dropped, err, pair.retryDrops)
				}
				for _, name := range withReplacedIndexes() {
					requireIndexState(t, store, name, false, false)
				}
				requireIndexState(t, store, replacement, true, true)
			})
		}
	}
}

// On a database whose graph_tuples is above the bound, the migrations record the small repeat key as
// owed. The retirement then drops neither older key, and graph_tuples still refuses a repeated claim.
// Once the job has built the small key, the retirement drops both, and the small key refuses it. It
// drops comments_artifact_id then too, whose replacement the same job builds. The way back drops the
// small key only once both older keys stand again.
func TestTheOlderRepeatKeysStandUntilTheOwedOneIsBuilt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, _ := openStepTestStore(t, WithLargeTableBytes(1))
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	claim := func(toKind, wantRefusedBy string) {
		t.Helper()
		_, err := store.Pool.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('issue', 'ACME-1', 'invented_state', $1, 'one', now(), '{"kind": "user", "id": "states"}', 7, true)`, toKind)
		var refused *pgconn.PgError
		switch {
		case wantRefusedBy == "" && err != nil:
			t.Fatalf("state a claim on a %s for the first time: %v", toKind, err)
		case wantRefusedBy != "" && (!errors.As(err, &refused) || refused.ConstraintName != wantRefusedBy):
			t.Fatalf("state the claim on a %s again: %v; want %s to refuse it", toKind, err, wantRefusedBy)
		}
	}
	claim("issue", "")
	claim("value", "")
	if _, _, found := indexValidity(t, store, "graph_tuples_repeat_key"); found {
		t.Fatal("the migrations built graph_tuples_repeat_key; want its build owed")
	}

	dropped, err := store.RetireIndexes(ctx)
	if !errors.Is(err, ErrIndexRetirementBehindBuild) || !strings.Contains(err.Error(), "public.graph_tuples_repeat_key") {
		t.Fatalf("RetireIndexes while the build is owed answered %q, %v; want ErrIndexRetirementBehindBuild naming public.graph_tuples_repeat_key", dropped, err)
	}
	if _, err := store.Pool.Exec(ctx, "create index graph_tuples_repeat_key on graph_tuples (source_event, seq)"); err != nil {
		t.Fatal(err)
	}
	if dropped, err := store.RetireIndexes(ctx); !errors.Is(err, ErrIndexRetirementDeferred) || errors.Is(err, ErrIndexRetirementBehindBuild) || len(dropped) != 0 {
		t.Fatalf("RetireIndexes with another index under the owed one's name answered %q, %v; want nothing dropped and a deferral that no build ends", dropped, err)
	}
	if _, err := store.Pool.Exec(ctx, "drop index graph_tuples_repeat_key"); err != nil {
		t.Fatal(err)
	}
	for _, name := range repeatKeyIndexes {
		requireIndexState(t, store, name, true, true)
	}
	claim("issue", "graph_tuples_once")
	claim("value", "graph_tuples_value_once")

	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Contains(built, publicIndexes("graph_tuples_repeat_key")[0]) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want graph_tuples_repeat_key among them", built, err)
	}
	want := slices.Concat([]string{"public.comments_artifact_id"}, repeatKeyIndexes)
	if dropped, err := store.RetireIndexes(ctx); err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("RetireIndexes once the build is done answered %q, %v; want %q", dropped, err, want)
	}
	claim("issue", "graph_tuples_repeat_key")
	claim("value", "graph_tuples_repeat_key")

	const down = "20261231003000_graph_tuples_repeat_key.down.sql"
	conn := connectForTest(t, ctx, store)
	refuses := func(while, why string) {
		t.Helper()
		var refused *pgconn.PgError
		if err := runDownFile(ctx, conn, down, readMigrationText(t, down)); !errors.As(err, &refused) || refused.Code != pgerrcode.RaiseException || !strings.Contains(refused.Message, why) {
			t.Fatalf("%s %s answered %v; want it to refuse, since %s", down, while, err, why)
		}
		requireIndexState(t, store, "public.graph_tuples_repeat_key", true, true)
	}
	const notBothStand = "graph_tuples_once and graph_tuples_value_once do not both stand as they were"
	refuses("with both older keys gone", notBothStand)
	claim("issue", "graph_tuples_repeat_key")
	claim("value", "graph_tuples_repeat_key")
	for _, index := range retiredIndexes {
		if index.replacement != "graph_tuples_repeat_key" {
			continue
		}
		refuses("before "+index.name+" is back", notBothStand)
		on := " index concurrently " + index.name + " on " + index.qualifiedTable() + " "
		for _, other := range []struct{ what, build string }{
			{"is not unique", "create" + on + index.build},
			{"has other columns", "create unique" + on + "(source_event, seq)"},
		} {
			if _, err := conn.Exec(ctx, other.build); err != nil {
				t.Fatalf("build %s that %s: %v", index.name, other.what, err)
			}
			refuses("while "+index.name+" "+other.what, notBothStand)
			if _, err := conn.Exec(ctx, "drop index "+index.name); err != nil {
				t.Fatal(err)
			}
		}
		failUnderLockTimeout(t, store, "lock table "+index.table+" in row exclusive mode", "create unique"+on+index.build)
		refuses("while "+index.name+" is not valid", notBothStand)
		if _, err := conn.Exec(ctx, "drop index "+index.name); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "create unique"+on+index.build); err != nil {
			t.Fatalf("build %s again: %v", index.name, err)
		}
	}
	retiring := connectForTest(t, ctx, store)
	if _, err := retiring.Exec(ctx, "select pg_advisory_lock($1)", IndexRetirementLockKey); err != nil {
		t.Fatal(err)
	}
	refuses("while a server retires indexes", "a server is dropping retired indexes")
	if _, err := retiring.Exec(ctx, "select pg_advisory_unlock($1)", IndexRetirementLockKey); err != nil {
		t.Fatal(err)
	}
	if err := runDownFile(ctx, conn, down, readMigrationText(t, down)); err != nil {
		t.Fatalf("%s with both older keys back: %v", down, err)
	}
	if _, _, found := indexValidity(t, store, "graph_tuples_repeat_key"); found {
		t.Fatalf("%s left graph_tuples_repeat_key", down)
	}
	claim("issue", "graph_tuples_once")
	claim("value", "graph_tuples_value_once")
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
	want := withReplacedIndexes("public.embeddings_cosine_ccnew")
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
	if want := withReplacedIndexes(retiredGraph, "public.embeddings_cosine_ccold"); err != nil || !slices.Equal(dropped, want) {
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
	want := withReplacedIndexes("public.embeddings_cosine_ccnew")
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
	want := withReplacedIndexes(retiredGraph)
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
	if want := withReplacedIndexes(retiredGraph, "public.embeddings_cosine_ccold"); err != nil || !slices.Equal(dropped, want) {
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
