//go:build testhooks

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// jobsBuild is an index that a store of its own on s's database owes, on a table that no step
// touches. start lets the background job build it, and returns once that build waits for the session
// pid. Its session carries the job's name and waits for a lock without a limit.
func jobsBuild(t *testing.T, s *Store) (start func(pid uint32) <-chan error) {
	t.Helper()
	ctx := testwait.Context(t)
	job := storeWithPool(t, s.Pool.Config().ConnString(), func(*pgxpool.Config) {})
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000010_owing.up.sql":   {Data: []byte("create table owing (v int)")},
		"29991231000011_owing_v.up.sql": {Data: markedBuildText("owing_v", "owing (v)")},
	})
	if err != nil {
		t.Fatal(err)
	}
	job.migrations = set
	job.largeTableBytes = -1
	if err := job.Migrate(ctx); err != nil {
		t.Fatalf("migrate the extra set, which records owing_v as owed: %v", err)
	}
	return func(pid uint32) <-chan error {
		t.Helper()
		built := make(chan error, 1)
		go func() {
			answer := <-startBuildOwedIndexes(ctx, job, nil, nil)
			if answer.err == nil && !slices.Contains(answer.built, IndexName{Schema: "public", Index: "owing_v"}) {
				answer.err = fmt.Errorf("the job built %v, want public.owing_v among them", answer.built)
			}
			built <- answer.err
		}()
		testwait.UntilBeforeAnswer(t, "the job's build to wait for the step", "the job", built, func() (struct{}, bool) {
			var waits bool
			err := s.Pool.QueryRow(ctx, `select coalesce(bool_or($2::int = any(pg_blocking_pids(pid))), false) from pg_stat_activity
				where datname = current_database() and application_name = $1`, IndexBuildApplication, int64(pid)).Scan(&waits)
			return struct{}{}, err == nil && waits
		})
		return built
	}
}

// A concurrent index build of another table does not wait out a step: the step's process sees at its
// next look that a session waits, and ends the step, whose clean-up runs to its end. That holds for
// any session, the one of the background job for owed indexes too. A look that finds nobody waiting
// leaves the step at work.
//
// Negative controls: a process that never looks leaves the build waiting for the step's whole
// minute; one that cancels at every look ends the step at the first; a look that passes over the
// job's session leaves its build waiting.
func TestAStepEndsForAConcurrentBuildThatWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		builder string
		prepare func(t *testing.T, s *Store) (start func(pid uint32) <-chan error)
	}{
		{"another session", func(t *testing.T, s *Store) func(pid uint32) <-chan error {
			return func(pid uint32) <-chan error { return buildElsewhere(t, s, pid) }
		}},
		{"the job for owed indexes", jobsBuild},
	} {
		t.Run(row.builder, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openStoreWithALongStep(t)
			build := row.prepare(t, s)
			fake := clocktest.New(time.Unix(0, 0))
			s.locking.Clock = fake
			ended := make(chan error, 1)
			go func() {
				step, err := s.CompactSearchIndex(ctx, compactedIndex)
				if step.Ran {
					err = errors.Join(err, errors.New("the step worked to its end"))
				}
				ended <- err
			}()
			first := fake.AwaitArmed(t, "the step's first look for a session that waits", 1)[0]
			pid := awaitStepAsleep(t, s)
			fake.Set(first)
			second := first.Add(searchIndexStepLookInterval)
			testwait.UntilBeforeAnswer(t, "the look after the one that found nobody", "the step", ended, func() (struct{}, bool) {
				return struct{}{}, slices.Contains(fake.Armed(), second)
			})
			awaitAsleep(t, s, pid)

			built := build(pid)
			fake.Set(second)
			if err := testwait.Receive(t, "the step to end", ended); !errors.Is(err, ErrSearchIndexStepGaveWay) || errors.Is(err, ErrSearchIndexStepCut) {
				t.Errorf("the step that a build waited for answered %v, want %v", err, ErrSearchIndexStepGaveWay)
			}
			if err := testwait.Receive(t, "the build to end", built); err != nil {
				t.Errorf("the build beside the step: %v", err)
			}
			if !cleanedUp(t, s) {
				t.Error("the clean-up of the step did not get to its end")
			}
			awaitStepLeaseFree(t, s)
		})
	}
}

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
	seedSearchItemsExec(t, s, "the rows of the owed join gone", `delete from search_items where id like 'joined-%'`)
	requireSearchItems(t, commentsOf(storedSearchItems(t, s)), commentsOf(expectedSearchItems(t, s)))
}

// The two kinds of work on the bm25 indexes that have a transaction, a name and a lease of their own.
var searchIndexWorks = []struct {
	name, application, lease, otherLease string
	written                              string // where the rows that it must not write are counted
	statement, server                    string // its statement_timeout, and searchIndexStepSession where it sets that
	run                                  func(context.Context, *Store) error
}{
	{"a step", SearchIndexStepApplicationName, searchIndexCompactionLease, searchIndexWriteOutLease, "pg_stat_xact_all_tables", "20min", "0 0 error", func(ctx context.Context, s *Store) error {
		step, err := s.CompactSearchIndex(ctx, compactedIndex)
		if err == nil && !step.Ran {
			return errors.New("the step joined nothing")
		}
		return err
	}},
	{"a write-out", SearchIndexWriteOutApplicationName, searchIndexWriteOutLease, searchIndexCompactionLease, "pg_stat_xact_user_tables", "4min", "", func(ctx context.Context, s *Store) error {
		return s.writeOutSearchIndex(ctx, compactedIndex, true)
	}},
}

// A step or a write-out whose process freezes between its statement and its COMMIT loses its session
// at the limit that each session of the store has for sitting idle in a transaction, and another
// process gets the lease. The work stands: it was published before.
//
// Negative controls: where the pool's sessions have no such limit, or a step lifts it, the frozen
// one keeps the lease for as long as it is frozen.
func TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams[idleTransactionSetting] = "1000"
			})
			before := oweAJoin(t, s, 0)
			seedSearchItemsExec(t, s, "a comment in the index's memory", savedComment, "first")
			other := connectForTest(t, ctx, s)
			s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) {
				testwait.Eventually(t, "another process to get the lease of the frozen one", func() bool {
					tx, err := other.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(ctx) }()
					return takeLease(t, tx, work.lease)
				})
			}
			if err := work.run(ctx, s); !ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
				t.Fatalf("%s that froze answered %v, want its session ended for sitting idle", work.name, err)
			}
			if after := compactionLevels(t, s); slices.Equal(after.Levels, before.Levels) {
				t.Errorf("after %s that froze %s reads %v as before it, want its work to stand", work.name, compactedIndex, after.Levels)
			}
		})
	}
}

// A step and a write-out each run under limits and a name of their own, but under their session's
// limit on sitting idle, and their connection goes back to the pool with what it had. Neither writes
// a row of a table of Dispatch, which is what lets a read that waits for open writers of events pass over
// them (textVersionsOpenWritersQuery): a row of the test's own shows that the count sees one. A step
// writes none of a system table either, and a write-out changes its index's row in pg_class.
//
// Negative controls: a step that sets no statement_timeout, or lets the server end its session, reads
// the session's; a step that writes a row counts 1.
func TestAStepHasItsOwnLimitsAndNameAndWritesNoRow(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			migrated := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["client_connection_check_interval"] = "1s"
				config.ConnConfig.RuntimeParams["transaction_timeout"] = "1h"
			})
			oweAJoin(t, migrated, 0)
			seedSearchItemsExec(t, migrated, "a comment in the index's memory", savedComment, "first")
			s, _ := singleConnection(t, migrated)
			requireOwnLimitsAndNoRow(t, s, work.application, work.written, work.statement, work.server, work.run)
		})
	}
}

func requireOwnLimitsAndNoRow(t *testing.T, s *Store, application, written, statement, server string, run func(context.Context, *Store) error) {
	t.Helper()
	ctx := testwait.Context(t)
	const settings = `select current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout'), current_setting('application_name'),
		current_setting('client_connection_check_interval') || ' ' || current_setting('transaction_timeout') || ' ' || current_setting('client_min_messages')`
	writtenRows := `select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0)::bigint from ` + written
	type bounds struct{ statement, lock, idle, name, server string }
	var before, inside, after bounds
	if err := s.Pool.QueryRow(ctx, settings).Scan(&before.statement, &before.lock, &before.idle, &before.name, &before.server); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(ctx context.Context, tx pgx.Tx) {
		if err := tx.QueryRow(ctx, settings).Scan(&inside.statement, &inside.lock, &inside.idle, &inside.name, &inside.server); err != nil {
			t.Errorf("read the limits: %v", err)
			return
		}
		var rows, witness int64
		if err := tx.QueryRow(ctx, writtenRows).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("the transaction wrote %d rows (%v), want none", rows, err)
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
	if err := run(ctx, s); err != nil || inside.name == "" {
		t.Fatalf("the work answered %v (its transaction was read: %v)", err, inside.name != "")
	}
	if err := s.Pool.QueryRow(ctx, settings).Scan(&after.statement, &after.lock, &after.idle, &after.name, &after.server); err != nil {
		t.Fatal(err)
	}
	if want := (bounds{statement, "40s", before.idle, application, cmp.Or(server, before.server)}); inside != want {
		t.Errorf("the work ran under %+v, want %+v", inside, want)
	}
	if after != before || after.name == inside.name {
		t.Errorf("after the work its connection holds %+v, want what it held before it, %+v", after, before)
	}
}

// A search at a past time is answered for a time after a running step or write-out began, since
// neither writes an event. Any other open transaction of the same role still ends the reach at its own
// start, since it may write an event that carries that time, and so does one that has the name without
// the lease that goes with it, or with that lease in shared mode, or the lease without the name.
//
// Negative controls: a query that does not leave the step out ends the reach at the step's start; a
// query that asks for the name alone, for the lease alone, for either lease, or for the lease in any
// mode, answers a reach after the start of the transaction that has it.
func TestAStepDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			requireNoHoldOnThePast(t, work.application, work.lease, work.otherLease, work.run)
		})
	}
}

func requireNoHoldOnThePast(t *testing.T, application, lease, otherLease string, run func(context.Context, *Store) error) {
	t.Helper()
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
			if oldest, hidden, err := oldestOpenWriter(ctx, s.Pool, privilege); err != nil || hidden || oldest != nil && !oldest.After(start) {
				t.Errorf("with %s the oldest open writer began at %v (hidden %v, %v), want none as old as the step's %s", privilege, oldest, hidden, err, start)
			}
		}
	}
	if err := run(ctx, s); err != nil || !reached {
		t.Fatalf("the work: %v (its transaction was read: %v)", err, reached)
	}

	for _, other := range []struct {
		what   string
		name   bool
		lease  string
		shared bool
	}{
		{what: "another transaction"},
		{what: "a transaction with the name and no lease", name: true},
		{what: "a transaction with the lease and another name", lease: lease},
		{what: "a transaction with the name and the lease of the other work", name: true, lease: otherLease},
		{what: "a transaction with the name and its lease in shared mode", name: true, shared: true},
	} {
		writer, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if other.name {
			if _, err := writer.Exec(ctx, `set local application_name = '`+application+`'`); err != nil {
				t.Fatal(err)
			}
		}
		if other.lease != "" && !takeLease(t, writer, other.lease) {
			t.Fatalf("%s did not get the free lease", other.what)
		}
		if other.shared {
			if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2))`, advisorystore.LeaseNamespace, lease); err != nil {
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

// storeWithItsReach is a store with nothing left to fill, so a search at a past time is answered for
// each time before the oldest open writer began.
func storeWithItsReach(t *testing.T) *Store {
	t.Helper()
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	return s
}

// beginEventWriter opens a transaction that has written an event, and answers when it began.
func beginEventWriter(t *testing.T, ctx context.Context, s *Store) (writer pgx.Tx, began time.Time) {
	t.Helper()
	writer, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.QueryRow(ctx, `insert into events (type, actor, payload, notify, seq)
		values ('session.updated', '{"kind":"session","id":"writer"}', '{}', false, 1) returning now()`).Scan(&began); err != nil {
		t.Fatal(err)
	}
	return writer, began
}

// requireTheReachPasses reads the reach until it passes start, when the statement that sends its error
// to ended began. requireTheReachStaysBehind reads it once, where an open writer began at start.
func requireTheReachPasses(t *testing.T, ctx context.Context, s *Store, statement string, start time.Time, ended <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the reach to pass the start of "+statement, statement, ended, func() (time.Time, bool) {
		reach, ok, err := s.TextVersionsReach(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return reach, ok && reach.After(start)
	})
}

func requireTheReachStaysBehind(t *testing.T, ctx context.Context, s *Store, writer string, start time.Time) {
	t.Helper()
	testwait.Eventually(t, "the database's clock to pass the writer's start and the margin", func() bool {
		return databaseNow(t, s.Pool).After(start.Add(10 * s.TextVersionsReachMargin))
	})
	if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.After(start) {
		t.Errorf("beside %s that began at %s the reach is %s (%v, %v), want a time no later than that start", writer, start, reach, ok, err)
	}
}

// A search at a past time is answered for a time after a VACUUM began, while the VACUUM still runs.
// A transaction that wrote an event still holds the search back where its latest statement is a VACUUM
// that PostgreSQL refused: what counts is that PostgreSQL shows a VACUUM of the session in progress,
// and not the text of its statement.
func TestAVacuumDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := storeWithItsReach(t)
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
	requireTheReachPasses(t, ctx, s, "the VACUUM", start, ended)

	writer, began := beginEventWriter(t, ctx, s)
	refused, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := refused.Exec(ctx, `vacuum slow_vacuum`); !ReadSQLState(err).Is(pgerrcode.ActiveSQLTransaction) {
		t.Fatalf("a VACUUM in a transaction: %v, want %s", err, pgerrcode.ActiveSQLTransaction)
	}
	var text string
	if err := s.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, writer.Conn().PgConn().PID()).Scan(&text); err != nil || text != `vacuum slow_vacuum` {
		t.Fatalf("control: the writer's latest statement reads %q (%v), want the refused VACUUM", text, err)
	}
	requireTheReachStaysBehind(t, ctx, s, "a writer whose VACUUM was refused", began)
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
		t.Errorf("control: the writer ends with %v, want its event committed", err)
	}
}

// A search at a past time is answered for a time after a concurrent index build of any session began,
// while the build still runs: each build waits at its first row for a session's lock, so no other
// transaction is open. A transaction that wrote an event and then builds an index, not concurrently,
// still holds the search back.
func TestAConcurrentIndexBuildDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := storeWithItsReach(t)
	seedSearchItemsExec(t, s, "a key that waits for a session's lock", `create function held_key(n integer) returns integer language plpgsql immutable
		as $$ begin perform pg_advisory_xact_lock_shared(4242); return n; end $$`)
	seedSearchItemsExec(t, s, "the concurrent build's table", `create table built_concurrently as select 1 as n`)
	seedSearchItemsExec(t, s, "the writer's table", `create table built_in_a_transaction as select 1 as n`)
	release := holdSessionLock(t, ctx, s, `select pg_advisory_lock(4242)`, false)
	held := func(pid uint32, command string) func() (time.Time, bool) {
		return func() (time.Time, bool) {
			t.Helper()
			var start *time.Time
			if err := s.Pool.QueryRow(ctx, `select (select a.xact_start from pg_stat_activity a join pg_stat_progress_create_index i using (pid)
				where a.pid = $1 and i.command = $2
				and exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and not l.granted))`, pid, command).Scan(&start); err != nil {
				t.Fatal(err)
			}
			if start == nil {
				return time.Time{}, false
			}
			return *start, true
		}
	}

	builder := connectForTest(t, ctx, s)
	concurrent := held(builder.PgConn().PID(), "CREATE INDEX CONCURRENTLY")
	built := make(chan error, 1)
	go func() {
		_, err := builder.Exec(ctx, `create index concurrently on built_concurrently (held_key(n))`)
		built <- err
	}()
	start := testwait.UntilBeforeAnswer(t, "the concurrent build to wait at its first row", "the concurrent build", built, concurrent)
	requireTheReachPasses(t, ctx, s, "the concurrent build", start, built)

	writer, began := beginEventWriter(t, ctx, s)
	plain := held(writer.Conn().PgConn().PID(), "CREATE INDEX")
	builtInside := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, `create index on built_in_a_transaction (held_key(n))`)
		builtInside <- err
	}()
	testwait.UntilBeforeAnswer(t, "the writer's build to wait at its first row", "the writer's build", builtInside, plain)
	requireTheReachStaysBehind(t, ctx, s, "a writer that builds an index in its transaction", began)
	if still, ok := concurrent(); !ok || !still.Equal(start) {
		t.Errorf("control: after the last read of the reach the concurrent build of %s is held: %t (since %s), want it still in progress", start, ok, still)
	}
	release()
	if err := testwait.Receive(t, "the writer's build", builtInside); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Errorf("control: the writer ends with %v, want its event committed", err)
	}
	if err := testwait.Receive(t, "the concurrent build", built); err != nil {
		t.Errorf("the concurrent build: %v", err)
	}
}

// A write-out runs beside a step: while a step that has joined segments still holds its transaction
// open, and so the lease of the steps, a write-out adds a segment to the same index and clears the note of
// a row that was saved before. The note of a row saved in that moment would stay until the step commits,
// since a step takes a transaction ID as it publishes its join. It has none while it joins, so then it
// holds back no note (TestTheNotesAreClearedWhileAStepRuns).
//
// Negative control: a write-out under the lease of the steps answers ErrSearchIndexStepHeld and
// leaves the note.
func TestAWriteOutRunsBesideAStep(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	oweAJoin(t, s, 0)
	if err := s.LeaveSearchIndexJoinsToSteps(ctx); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, s, "a comment", savedComment, "first")
	reached := false
	s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) {
		s.beforeSearchIndexStepCommit = nil
		reached = true
		before := compactionLevels(t, s).Levels
		testwait.Eventually(t, "the write-out to clear every note beside the step", func() bool {
			due, err := s.SearchItemsUnwritten(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.WriteOutSearchIndexes(ctx, due, true); err != nil {
				t.Fatalf("the write-out beside a step answered %v", err)
			}
			return len(unwrittenNotes(t, s)) == 0
		})
		if after := compactionLevels(t, s).Levels; after[0] != before[0]+1 {
			t.Errorf("beside the step the write-out moved the segments of %s from %v to %v, want one more", compactedIndex, before, after)
		}
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran || !reached {
		t.Fatalf("the step beside a write-out answers %+v, %v (its transaction was read: %v), want its join", step, err, reached)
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

// TestABuiltKeywordIndexIsWrittenOutWithItsBuild saves a comment between the build of its keyword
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
			seedSearchItemsExec(t, s, "a comment beside the build", savedComment, "late")
		}
		return nil
	}
	if _, err := s.BuildSearchIndexes(ctx); err != nil || saved != 1 {
		t.Fatalf("the build saved %d comments beside it: %v, want one", saved, err)
	}
	built := compactionLevels(t, s)
	seedSearchItemsExec(t, s, "a write-out", `select bm25_spill_index('`+compactedIndex+`')`)
	if again := compactionLevels(t, s); len(built.Levels) == 0 || built.Levels[0] != 1 || !slices.Equal(again.Levels, built.Levels) {
		t.Errorf("the built index has the segments %v, and %v after one more write-out, want one segment at the first level both times", built.Levels, again.Levels)
	}
}
