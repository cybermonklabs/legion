//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// While a step's transaction stands, it holds the lease of the steps and no other advisory lock, so
// the worker of another process takes the search items lock and writes. Its session gives up a wait
// for a lock after 2 s.
//
// Negative control: a step that takes the search items lock makes the worker's batch fail.
func TestAWorkerBatchWritesWhileAStepsTransactionStands(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	facts.LoadHandWrittenRows(t, s.Pool)
	seedSearchItemsProject(t, s)
	seedSearchItemsIssue(t, s, 1, "The comment's issue")
	drainSearchItems(t, s)
	before := oweAJoin(t, s, 0)
	seedSearchItemsExec(t, s, "a comment for the worker", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'written beside a step')`, searchItemsAlice)
	worker, _ := singleConnection(t, s)
	if _, err := worker.Pool.Exec(ctx, `set lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) {
		var locks, leases int
		if err := s.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where classid = $2::int::oid and objid = hashtext($3)::oid and objsubid = 2)
			  from pg_locks where locktype = 'advisory' and granted and pid = $1`,
			int64(BackendPID(tx)), advisorystore.LeaseNamespace, searchIndexCompactionLease).Scan(&locks, &leases); err != nil || locks != 1 || leases != 1 {
			t.Errorf("the step holds %d advisory locks, the lease of the steps %d times (%v), want that lease alone", locks, leases, err)
			return
		}
		if taken, _, holds, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || !holds || taken != 1 {
			t.Errorf("the worker's batch beside the step took %d rows, held its lease %v and answered %v, want 1 row under the lease", taken, holds, err)
		}
	}
	step, err := s.CompactSearchIndex(ctx, compactedIndex)
	if err != nil {
		t.Fatal(err)
	}
	if !step.Ran || step.Levels[0] >= before.Levels[0] || !slices.Equal(step.LevelsBefore, before.Levels) {
		t.Errorf("the step answered %+v from %v, want a join that leaves fewer segments at level 0", step, before.Levels)
	}
	requireSearchItems(t, commentsOf(storedSearchItems(t, s)), commentsOf(expectedSearchItems(t, s)))
}

// A step whose process freezes between its statement and its COMMIT loses its session at the limit
// that each session of the store has for sitting idle in a transaction, and another process's step
// gets the lease. The join stands: the step had published it.
//
// Negative controls: where the pool's sessions have no such limit, or a step lifts it, the frozen
// step keeps the lease for as long as it is frozen.
func TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[idleTransactionSetting] = "1000"
	})
	before := oweAJoin(t, s, 0)
	other := connectForTest(t, ctx, s)
	s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) {
		testwait.Eventually(t, "another process's step to get the lease of the frozen one", func() bool {
			tx, err := other.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			return takeStepLease(t, tx)
		})
	}
	step, err := s.CompactSearchIndex(ctx, compactedIndex)
	if !ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		t.Fatalf("the frozen step answered %+v, %v, want its session ended for sitting idle", step, err)
	}
	if after := compactionLevels(t, s); after.Levels[0] >= before.Levels[0] {
		t.Errorf("after the frozen step %s reads %v, want its join to stand over %v", compactedIndex, after.Levels, before.Levels)
	}
}

// A step runs under its own limits and its own name, but under its session's limit on sitting idle,
// and its connection goes back to the pool with what it had. It writes no row of any table, which is
// what lets a read that waits for open writers of events pass over it
// (textVersionsOpenWritersQuery): a row of the test's own shows that the count sees one.
//
// Negative controls: a step that sets no statement_timeout reads the session's; a step that writes
// a row counts 1.
func TestAStepHasItsOwnLimitsAndNameAndWritesNoRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrated := openTestStore(t)
	oweAJoin(t, migrated, 0)
	s, _ := singleConnection(t, migrated)
	const settings = `select current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout'), current_setting('application_name')`
	const writtenRows = `select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0)::bigint from pg_stat_xact_all_tables`
	type bounds struct{ statement, lock, idle, name string }
	var before, inside, after bounds
	if err := s.Pool.QueryRow(ctx, settings).Scan(&before.statement, &before.lock, &before.idle, &before.name); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(ctx context.Context, tx pgx.Tx) {
		if err := tx.QueryRow(ctx, settings).Scan(&inside.statement, &inside.lock, &inside.idle, &inside.name); err != nil {
			t.Errorf("read the step's limits: %v", err)
			return
		}
		var written, witness int64
		if err := tx.QueryRow(ctx, writtenRows).Scan(&written); err != nil || written != 0 {
			t.Errorf("the step's transaction wrote %d rows (%v), want none", written, err)
			return
		}
		if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('comment', 'witness')`); err != nil {
			t.Errorf("write the witness: %v", err)
			return
		}
		if err := tx.QueryRow(ctx, writtenRows).Scan(&witness); err != nil || witness != 1 {
			t.Errorf("control: after one insert the transaction counts %d rows (%v), want 1", witness, err)
		}
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Fatalf("the step answered %+v, %v, want a join", step, err)
	}
	if err := s.Pool.QueryRow(ctx, settings).Scan(&after.statement, &after.lock, &after.idle, &after.name); err != nil {
		t.Fatal(err)
	}
	if want := (bounds{"4min", "40s", before.idle, SearchIndexStepApplicationName}); inside != want {
		t.Errorf("the step ran under %+v, want %+v", inside, want)
	}
	if after != before || after.name == inside.name {
		t.Errorf("after the step its connection holds %+v, want what it held before it, %+v", after, before)
	}
}

// A search at a past time is answered for a time after a running step began, since a step writes no
// event. Any other open transaction of the same role still ends the reach at its own start, since it
// may write an event that carries that time, and so does one that has the name of a step without the
// lease of the steps, or with that lease in shared mode, or the lease without the name.
//
// Negative controls: a query that does not leave the step out ends the reach at the step's start; a
// query that asks for the name alone, for the lease alone, or for the lease in any mode, answers a
// reach after the start of the transaction that has it.
func TestAStepDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	oweAJoin(t, s, 0)
	justAfter := func(tx pgx.Tx) (start, cut time.Time) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select now()`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		cut = start.Add(time.Millisecond)
		testwait.Eventually(t, "the database's clock to pass the cut and the margin", func() bool {
			return databaseNow(t, s.Pool).After(cut.Add(10 * s.TextVersionsReachMargin))
		})
		return start, cut
	}
	reached := false
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) {
		reached = true
		start, cut := justAfter(tx)
		if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.Before(cut) {
			t.Errorf("beside the step, which began at %s, the reach is %s (%v, %v), want a time after that start", start, reach, ok, err)
		}
		for _, privilege := range []string{"INSERT", "UPDATE"} {
			var oldest *time.Time
			var hidden bool
			if err := s.Pool.QueryRow(ctx, textVersionsOpenWritersQuery, privilege).Scan(&oldest, &hidden); err != nil || hidden || oldest != nil && !oldest.After(start) {
				t.Errorf("with %s the oldest open writer began at %v (hidden %v, %v), want none as old as the step's %s", privilege, oldest, hidden, err, start)
			}
		}
	}
	if _, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !reached {
		t.Fatalf("the step: %v (its transaction was read: %v)", err, reached)
	}

	for _, other := range []struct {
		what                string
		name, lease, shared bool
	}{
		{what: "another transaction"},
		{what: "a transaction with the name of a step and no lease", name: true},
		{what: "a transaction with the lease of the steps and another name", lease: true},
		{what: "a transaction with the name of a step and its lease in shared mode", name: true, shared: true},
	} {
		writer, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if other.name {
			if _, err := writer.Exec(ctx, `set local application_name = '`+SearchIndexStepApplicationName+`'`); err != nil {
				t.Fatal(err)
			}
		}
		if other.lease && !takeStepLease(t, writer) {
			t.Fatalf("%s did not get the free lease", other.what)
		}
		if other.shared {
			if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2))`, advisorystore.LeaseNamespace, searchIndexCompactionLease); err != nil {
				t.Fatal(err)
			}
		}
		start, _ := justAfter(writer)
		if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.After(start) {
			t.Errorf("beside %s, which began at %s, the reach is %s (%v, %v), want a time no later than that start", other.what, start, reach, ok, err)
		}
		if err := writer.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// A search at a past time is answered for a time after a VACUUM began, while the VACUUM still runs.
// A transaction that wrote an event still holds the search back where its latest statement is a VACUUM
// that PostgreSQL refused: what counts is that PostgreSQL shows a VACUUM of the session in progress,
// and not the text of its statement.
func TestAVacuumDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	seedSearchItemsExec(t, s, "a table of 200 pages", `create table slow_vacuum with (autovacuum_enabled = false)
		as select repeat(md5(i::text), 60) as words from generate_series(1, 800) i`)
	conn := connectForTest(t, ctx, s)
	if _, err := conn.Exec(ctx, `select set_config('vacuum_cost_delay', '100ms', false), set_config('vacuum_cost_limit', '1', false)`); err != nil {
		t.Fatal(err)
	}
	vacuum, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		_, err := conn.Exec(vacuum, `vacuum slow_vacuum`)
		ended <- err
	}()
	running := func() (time.Time, bool) {
		t.Helper()
		var start *time.Time
		if err := s.Pool.QueryRow(ctx, `select (select a.xact_start from pg_stat_activity a join pg_stat_progress_vacuum v using (pid)
			where v.relid = 'slow_vacuum'::regclass)`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		if start == nil {
			return time.Time{}, false
		}
		return *start, true
	}
	start := testwait.UntilBeforeAnswer(t, "the VACUUM to run", "the VACUUM", ended, running)
	testwait.UntilBeforeAnswer(t, "the reach to pass the VACUUM's start", "the VACUUM", ended, func() (time.Time, bool) {
		reach, ok, err := s.TextVersionsReach(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return reach, ok && reach.After(start)
	})

	writer, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var event int64
	var began time.Time
	if err := writer.QueryRow(ctx, `insert into events (type, actor, payload, notify, seq)
		values ('session.updated', '{"kind":"session","id":"writer"}', '{}', false, 1) returning id, now()`).Scan(&event, &began); err != nil {
		t.Fatal(err)
	}
	refused, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := refused.Exec(ctx, `vacuum slow_vacuum`); !ReadSQLState(err).Is(pgerrcode.ActiveSQLTransaction) {
		t.Fatalf("a VACUUM in a transaction: %v, want %s", err, pgerrcode.ActiveSQLTransaction)
	}
	testwait.Eventually(t, "the database's clock to pass the writer's start and the margin", func() bool {
		return databaseNow(t, s.Pool).After(began.Add(10 * s.TextVersionsReachMargin))
	})
	var text string
	if err := s.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, writer.Conn().PgConn().PID()).Scan(&text); err != nil || text != `vacuum slow_vacuum` {
		t.Fatalf("control: the writer's latest statement reads %q (%v), want the refused VACUUM", text, err)
	}
	if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.After(began) {
		t.Errorf("beside an open writer that began at %s and sent a VACUUM, the reach is %s (%v, %v), want a time no later than that start", began, reach, ok, err)
	}

	if still, ok := running(); !ok || !still.Equal(start) {
		t.Errorf("control: after the last read of the reach the VACUUM of %s runs: %t (since %s), want it still in progress", start, ok, still)
	}
	stop()
	if err := testwait.Receive(t, "the VACUUM to stop", ended); err == nil {
		t.Error("the VACUUM ended by itself, want it cancelled")
	}
	if err := refused.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var written bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from events where id = $1)`, event).Scan(&written); err != nil || !written {
		t.Errorf("control: the writer's event stands: %t (%v), want it written after the refused VACUUM", written, err)
	}
}

func commentsOf(rows map[SearchItemKey]searchItemRow) map[SearchItemKey]searchItemRow {
	comments := map[SearchItemKey]searchItemRow{}
	for key, row := range rows {
		if key.Kind == "comment" {
			comments[key] = row
		}
	}
	return comments
}

// TestABuiltKeywordIndexIsWrittenOutWithItsBuild saves a message between the build of its keyword
// index and the end of the builder's work, as a save beside a concurrent build puts a row into the
// new index's memory. That row's note can be cleared before the worker looks at the new index, so the
// builder writes the memory out itself, and a write-out after it finds nothing.
//
// Negative control: a builder that leaves the memory as it is leaves the row to the second write-out.
func TestABuiltKeywordIndexIsWrittenOutWithItsBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "a database without the index", `drop index `+compactedIndex)
	saved := 0
	s.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
		if strings.Contains(statement, compactedIndex) {
			saved++
			seedSearchItemsExec(t, s, "a message beside the build", savedMessage, "late")
		}
		return nil
	}
	if _, err := s.BuildSearchIndexes(ctx); err != nil || saved != 1 {
		t.Fatalf("the build saved %d messages beside it: %v, want one", saved, err)
	}
	built := compactionLevels(t, s)
	seedSearchItemsExec(t, s, "a write-out", `select bm25_spill_index('`+compactedIndex+`')`)
	if again := compactionLevels(t, s); len(built.Levels) == 0 || built.Levels[0] != 1 || !slices.Equal(again.Levels, built.Levels) {
		t.Errorf("the built index has the segments %v, and %v after one more write-out, want one segment at the first level both times", built.Levels, again.Levels)
	}
}
