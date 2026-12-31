//go:build testhooks

package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASearchFirstTryIsRecordedBeforeTheKeyAndSurvivesAnotherStore(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"search_items_kind_written_at", "search_items_bm25_comment"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			ctx := context.Background()
			otherTaskExec(t, database, "drop index "+name)
			free := holdKey(t, database, SearchIndexLockKey, false)
			defer free()
			index := searchIndexNamed(t, name)
			if _, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); !errors.Is(err, ErrSearchIndexBuildHeld) {
				t.Fatalf("the first held pass = %v, want ErrSearchIndexBuildHeld", err)
			}
			row := firstTryRow(t, database, name)
			if row.version != 0 || row.table != "search_items" {
				t.Fatalf("first try = %+v, want version 0 on search_items", row)
			}
			if _, err := database.Pool.Exec(ctx, "update index_build_declarations set owed_since = now() - interval '7 hours' where index_name = $1", name); err != nil {
				t.Fatal(err)
			}
			if _, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); !errors.Is(err, ErrSearchIndexBuildHeld) {
				t.Fatalf("the later held pass = %v, want ErrSearchIndexBuildHeld", err)
			}
			earlier := openStoreAt(t, database.Pool.Config().ConnString())
			rows, err := earlier.DeclaredIndexes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Index == name && row.Age > 6*time.Hour && row.Version == 0 {
					return
				}
			}
			t.Fatalf("another store reads %v, want %s overdue from its first try", rows, name)
		})
	}
}

// TestAMeaningGraphsFirstTryIsItsFirstTurn: two partitions wait for their graphs. Each pass beside
// the owed job's key ends at the first graph's turn, so that graph alone has a first try, and a later
// turn leaves its time as it is. Such a row is no index that goes before the graphs: once the key is
// free, a pass that lets owed indexes go first builds them all, and the next read finds no first try.
func TestAMeaningGraphsFirstTryIsItsFirstTurn(t *testing.T) {
	t.Parallel()
	database := openLabelTestStore(t)
	ctx := context.Background()
	otherTaskExec(t, database, "insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@example.test')")
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	otherTaskExec(t, database, "update meaning_vectors_fill set done = true, paused = false, requires_backup = false")
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	budget := GraphBuildBudget{OwedFirst: 6 * time.Hour}
	free := holdKey(t, database, OwedIndexLockKey, false)
	var before firstTryDeclaration
	var turn string
	for i := range 2 {
		if _, err := database.BuildMeaningVectorIndexes(ctx, budget); !errors.Is(err, ErrIndexBuildDeferred) {
			t.Fatalf("the pass beside the owed job's key = %v, want ErrIndexBuildDeferred", err)
		}
		rows := meaningFirstTries(t, database)
		if len(rows) != 1 || i != 0 && rows[0] != turn {
			t.Fatalf("after pass %d the first tries are %q, want the first graph's alone, the same at each pass", i+1, rows)
		}
		turn = rows[0]
		row := firstTryRow(t, database, turn)
		if i == 0 {
			otherTaskExec(t, database, "update index_build_declarations set owed_since = owed_since - interval '1 hour' where version = 0")
			before = firstTryRow(t, database, turn)
		} else if !row.since.Equal(before.since) {
			t.Fatalf("the later turn moved the first try from %s to %s", before.since, row.since)
		}
	}
	free()
	if built, err := database.BuildMeaningVectorIndexes(ctx, budget); err != nil || len(built) != 2*len(MeaningGraphKinds) {
		t.Fatalf("the pass once the key is free built %d graphs %q, %v; want every graph of both partitions", len(built), built, err)
	}
	if _, err := database.DeclaredIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := meaningFirstTries(t, database); len(rows) != 0 {
		t.Fatalf("with every graph built the first tries are %q, want none", rows)
	}
}

func TestACompletedBackgroundBuildClearsItsFirstTryAndALaterDropStartsAnother(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	index := searchIndexNamed(t, "search_items_kind_written_at")
	otherTaskExec(t, database, "drop index "+index.Name)
	free := holdKey(t, database, SearchIndexLockKey, false)
	if _, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatal(err)
	}
	before := firstTryRow(t, database, index.Name).since
	free()
	if _, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, database, index.Name)
	otherTaskExec(t, database, "drop index "+index.Name)
	free = holdKey(t, database, SearchIndexLockKey, false)
	defer free()
	if _, err := database.buildSearchIndexes(ctx, []SearchIndex{index}); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatal(err)
	}
	if after := firstTryRow(t, database, index.Name).since; !after.After(before) {
		t.Fatalf("the new first try %s is not after the completed try %s", after, before)
	}
}

func TestAnOlderBuiltinProcessKeepsTheBM25FirstTryUntilTheDatabaseDropsPgTextsearch(t *testing.T) {
	t.Parallel()
	newer := openTestStore(t)
	ctx := context.Background()
	ranking, err := readSearchRanking(ctx, newer.Pool, nil)
	if err != nil || ranking.Ranker() != RankerBM25 {
		t.Fatalf("premise: the database ranks with %v (%v), want BM25", ranking.Ranker(), err)
	}
	newer.ranking.Store(&ranking)
	older := openStoreAt(t, newer.Pool.Config().ConnString())
	builtin := ranksBuiltin(textsearchNotLoaded)
	older.ranking.Store(&builtin)
	bm25 := searchIndexNamed(t, "search_items_bm25_comment")
	otherTaskExec(t, newer, "drop index search_items_kind_written_at, "+bm25.Name)
	free := holdKey(t, newer, SearchIndexLockKey, false)
	defer free()
	if _, err := newer.BuildSearchIndexes(ctx); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatalf("the newer process's held pass = %v, want ErrSearchIndexBuildHeld", err)
	}
	before := firstTryRow(t, newer, bm25.Name)
	if err := older.ClearSearchIndexFirstTries(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := older.BuildSearchIndexes(ctx); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatalf("the older process's held pass = %v, want ErrSearchIndexBuildHeld", err)
	}
	if _, err := newer.BuildSearchIndexes(ctx); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatalf("the newer process's later held pass = %v, want ErrSearchIndexBuildHeld", err)
	}
	if after := firstTryRow(t, newer, bm25.Name); !after.since.Equal(before.since) {
		t.Fatalf("the older built-in process moved the first try of %s from %s to %s", bm25.Name, before.since, after.since)
	}
	otherTaskExec(t, newer, "drop extension pg_textsearch cascade")
	if err := older.ClearSearchIndexFirstTries(ctx); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, newer, bm25.Name)
}

func TestTheDeclarationsReadDeletesOnlyBuiltFirstTries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	otherTaskExec(t, database, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values
		(0, 'public', 'search_items', 'search_items_kind_written_at', now()),
		(1, 'public', 'search_items', 'search_items_search', now()) on conflict do nothing`)
	if _, err := database.DeclaredIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, database, "search_items_kind_written_at")
	if row := firstTryRow(t, database, "search_items_search"); row.version != 1 {
		t.Fatalf("a migration's declaration changed: %+v", row)
	}
}

func TestARetirementDeletesTheFirstTryOfItsIndex(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	otherTaskExec(t, database, "create table first_try_retired (k integer); create index first_try_retired_k on first_try_retired (k)")
	otherTaskExec(t, database, "insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (0, 'public', 'first_try_retired', 'first_try_retired_k', now())")
	database.retired = []retiredIndex{{schema: "public", table: "first_try_retired", name: "first_try_retired_k"}}
	if _, err := database.RetireIndexes(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, database, "first_try_retired_k")
}

type firstTryDeclaration struct {
	version int64
	table   string
	since   time.Time
}

func firstTryRow(t *testing.T, database *Store, name string) firstTryDeclaration {
	t.Helper()
	var row firstTryDeclaration
	if err := database.Pool.QueryRow(context.Background(), "select version, table_name, owed_since from index_build_declarations where schema = 'public' and index_name = $1", name).Scan(&row.version, &row.table, &row.since); err != nil {
		t.Fatalf("read the first try of %s: %v", name, err)
	}
	return row
}

func requireNoFirstTry(t *testing.T, database *Store, name string) {
	t.Helper()
	var version int64
	err := database.Pool.QueryRow(context.Background(), "select version from index_build_declarations where schema = 'public' and index_name = $1 and version = 0", name).Scan(&version)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the first try of %s = %d (%v), want no row", name, version, err)
	}
}

func TestReviewProbeASwapBetweenTheReadAndTheFirstTryLeavesNoRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	withTheEarlierWordIndex(t, database)
	index := searchIndexNamed(t, wordIndex)
	next := searchIndexNext(wordIndex)
	gate := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "insert into public.index_build_declarations") && strings.Contains(data.SQL, "'search_items'")
	})
	defer gate.open()
	late := owedStoreAtBoundary(t, database, gate)
	type outcome struct {
		built []SearchIndexBuildResult
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		built, err := late.buildSearchIndexes(context.Background(), []SearchIndex{index})
		done <- outcome{built, err}
	}()
	testwait.Receive(t, "the late worker's insert, after its read of the names", gate.arrived)
	built, err := database.buildSearchIndexes(context.Background(), []SearchIndex{index})
	if err != nil || len(built) != 1 {
		t.Fatalf("the first worker's pass = %+v, %v; want one index built", built, err)
	}
	requireNoFirstTry(t, database, next)
	gate.open()
	got := testwait.Receive(t, "the late worker's pass", done)
	if got.err != nil || len(got.built) != 0 {
		t.Fatalf("the late worker's pass = %+v, %v; want nothing built and no error", got.built, got.err)
	}
	ready, err := database.SearchIndexesReady(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), "update index_build_declarations set owed_since = now() - interval '7 hours' where version = 0"); err != nil {
		t.Fatal(err)
	}
	rows, err := database.DeclaredIndexes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	left := 0
	for _, row := range rows {
		t.Logf("DeclaredIndexes answers version %d, %s, age %s", row.Version, row.Index, row.Age)
		if row.Index == next {
			left++
		}
	}
	t.Logf("SearchIndexesReady = %v, so the build loop ends here", ready)
	if err := database.ClearSearchIndexFirstTries(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireNoFirstTry(t, database, next)
	t.Logf("ClearSearchIndexFirstTries leaves no row of %s", next)
	if left != 0 {
		t.Errorf("a first try of %s stands after both passes ended with no error; want none", next)
	}
}
