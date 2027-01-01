//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheInStepSearchBuildLeavesADefinitionChangeToTheBackgroundPass(t *testing.T) {
	t.Parallel()
	replacement := searchIndexStatement(searchIndexNext(wordIndex), searchIndexNamed(t, wordIndex).Definition)
	names := []string{wordIndex, searchIndexNext(wordIndex), searchIndexOld(wordIndex)}
	for _, row := range []struct{ name, statement string }{
		{name: "an earlier definition"},
		{name: "a replacement built and not swapped", statement: replacement},
		{name: "a replaced index left behind", statement: "create index " + searchIndexOld(wordIndex) + " on search_items (written_at)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			withTheEarlierWordIndex(t, database)
			if row.statement != "" {
				otherTaskExec(t, database, row.statement)
			}
			before := searchIndexesOnTable(t, database)
			built, err := database.BuildSearchIndexesInStep(ctx)
			if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
				t.Fatalf("the in-step pass = %+v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
			}
			after := searchIndexesOnTable(t, database)
			for _, name := range names {
				if after[name] != before[name] {
					t.Errorf("after the in-step pass %s is index %d; want it untouched, %d", name, after[name], before[name])
				}
			}
			if _, err := database.BuildSearchIndexes(ctx); err != nil {
				t.Fatalf("the background pass: %v", err)
			}
			requireWordIndexReady(t, database, readWordIndex(t, database), "after the background pass")
		})
	}
}

func TestAReplacementsFirstTryStandsUnderItsOwnNameUntilItsSwap(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	withTheEarlierWordIndex(t, database)
	next := searchIndexNext(wordIndex)
	free := holdKey(t, database, SearchIndexLockKey, false)
	if _, err := database.BuildSearchIndexes(ctx); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatalf("the held pass = %v, want ErrSearchIndexBuildHeld", err)
	}
	first := firstTryRow(t, database, next)
	if first.version != 0 || first.table != "search_items" {
		t.Fatalf("the replacement's first try = %+v, want version 0 on search_items", first)
	}
	requireNoFirstTry(t, database, wordIndex)
	if err := database.ClearSearchIndexFirstTries(ctx); err != nil {
		t.Fatal(err)
	}
	if after := firstTryRow(t, database, next); !after.since.Equal(first.since) {
		t.Fatalf("a worker's start moved the replacement's first try from %s to %s", first.since, after.since)
	}
	free()
	stood := map[string]bool{}
	database.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
		var stands bool
		err := database.Pool.QueryRow(ctx, "select exists (select from index_build_declarations where version = 0 and index_name = $1)", next).Scan(&stands)
		stood[statement] = stands
		return err
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the pass that replaces the index: %v", err)
	}
	for _, statement := range searchIndexSwapStatements(wordIndex) {
		if !stood[statement] {
			t.Errorf("the replacement's first try was gone at %q, before the swap's commit", statement)
		}
	}
	if standing, ran := stood["commit"]; !ran || standing {
		t.Errorf("right after the swap's commit the replacement's first try stands: %t (hook ran: %t); want it deleted with the swap", standing, ran)
	}
}

// TestAReplacementBuiltAgainCountsFromTheDropOfTheLastOne: a finished replacement of another definition
// than the one a pass wants has no first try, since it stands built. The pass drops it, and the build
// that takes its place has a row from then on, which its swap deletes.
func TestAReplacementBuiltAgainCountsFromTheDropOfTheLastOne(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	withTheEarlierWordIndex(t, database)
	next := searchIndexNext(wordIndex)
	otherTaskExec(t, database, "create index "+next+" on search_items (written_at)")
	var started time.Time
	if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&started); err != nil {
		t.Fatal(err)
	}
	release, _ := holdSnapshot(t, database)
	answered := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := database.BuildSearchIndexes(ctx)
		answered <- searchBuildAnswer{built, err}
	}()
	awaitIndexBuildPhase(t, database, next, "waiting for old snapshots")
	if row := firstTryRow(t, database, next); row.version != 0 || row.table != "search_items" || row.since.Before(started) {
		t.Errorf("the new replacement's first try = %+v, want version 0 on search_items since %s or later", row, started)
	}
	requireNoFirstTry(t, database, wordIndex)
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if answer := testwait.Receive(t, "the pass that builds the replacement again", answered); answer.err != nil {
		t.Fatalf("the pass = %+v, want the replacement built and swapped in", answer)
	}
	requireWordIndexReady(t, database, readWordIndex(t, database), "after the pass")
	requireNoFirstTry(t, database, next)
}

func TestAReplacementNoLongerNeededLosesItsFirstTry(t *testing.T) {
	t.Parallel()
	next := searchIndexNext(wordIndex)
	record := "insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (0, 'public', 'search_items', '" + next + "', now())"

	t.Run("at a worker's start, where no index stands under its name", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		otherTaskExec(t, database, record)
		if err := database.ClearSearchIndexFirstTries(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		requireNoFirstTry(t, database, next)
	})

	for _, row := range []struct{ name, before string }{
		{name: "with the drop of its leftover"},
		{name: "with the drop of its leftover, where the index itself is missing", before: "drop index " + wordIndex},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			if row.before != "" {
				otherTaskExec(t, database, row.before)
			}
			otherTaskExec(t, database, "insert into search_items (kind, id, written_at, node_kind, node_id, text, search) values ('comment', 'stale-next', now(), 'comment', 'stale-next', 'stale', to_tsvector('english', 'stale'))")
			otherTaskExec(t, database, record)
			if _, err := database.Pool.Exec(ctx, "create index concurrently "+next+" on search_items ((length(id) / 0))"); err == nil {
				t.Fatal("the build meant to fail at its first row built the index")
			}
			if err := database.ClearSearchIndexFirstTries(ctx); err != nil {
				t.Fatal(err)
			}
			firstTryRow(t, database, next)
			if _, err := database.BuildSearchIndexes(ctx); err != nil {
				t.Fatalf("the pass that drops the leftover: %v", err)
			}
			if _, _, found := indexValidity(t, database, next); found {
				t.Fatalf("%s stands after the pass", next)
			}
			requireNoFirstTry(t, database, next)
		})
	}
}

func TestAReplacementAndItsDropGiveWayToAMigrationOfTheirTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	withTheEarlierWordIndex(t, database)
	pass := func() <-chan searchBuildAnswer {
		answered := make(chan searchBuildAnswer, 1)
		go func() {
			built, err := database.BuildSearchIndexes(ctx)
			answered <- searchBuildAnswer{built, err}
		}()
		return answered
	}
	requireGaveWay := func(what string, answered <-chan searchBuildAnswer) {
		t.Helper()
		answer := testwait.Receive(t, what+" to give way", answered)
		if !errors.Is(answer.err, ErrIndexBuildGaveWay) || !ReadSQLState(answer.err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("%s = %+v, want ErrIndexBuildGaveWay with SQLSTATE 57014", what, answer)
		}
	}

	release, _ := holdSnapshot(t, database)
	answered := pass()
	awaitIndexBuildPhase(t, database, searchIndexNext(wordIndex), "waiting for old snapshots")
	migrateBesideOtherTaskAt(t, database, 29991231000998, "alter table search_items add column give_way_build integer")
	requireGaveWay("the replacement's build", answered)
	if err := release(); err != nil {
		t.Fatal(err)
	}

	if built, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the pass after the migration = %+v, %v; want the replacement built and swapped in", built, err)
	}
	otherTaskExec(t, database, "create index "+searchIndexOld(wordIndex)+" on search_items (written_at)")
	holder := connectForTest(t, ctx, database)
	otherTaskConnExec(t, holder, "begin; savepoint held; select from search_items limit 1")
	answered = pass()
	testwait.UntilBeforeAnswer(t, "the drop of the replaced index to wait for the reader", "BuildSearchIndexes", answered, func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks w join pg_stat_activity a on a.pid = w.pid
			where a.datname = current_database() and a.query like 'drop index concurrently%'
			and a.application_name = $1 and w.locktype = 'virtualxid' and not w.granted)`, IndexBuildApplication).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	otherTaskConnExec(t, holder, "rollback to savepoint held")
	migrateBesideOtherTask(t, database, "alter table search_items add column give_way_drop integer")
	requireGaveWay("the drop of the replaced index", answered)
	otherTaskConnExec(t, holder, "rollback")
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the last pass: %v", err)
	}
	requireWordIndexReady(t, database, readWordIndex(t, database), "after both passes gave way")
}
