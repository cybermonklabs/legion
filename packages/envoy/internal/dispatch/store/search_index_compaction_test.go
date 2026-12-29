package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const compactedIndex = "search_items_bm25_message"

func compactionLevels(t *testing.T, s *Store) SearchIndexLevels {
	t.Helper()
	levels, err := s.SearchIndexLevels(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(levels, func(l SearchIndexLevels) bool { return l.Index == compactedIndex })
	if len(levels) != 9 || at < 0 {
		t.Fatalf("SearchIndexLevels read %+v, want the nine bm25 indexes and %s among them", levels, compactedIndex)
	}
	return levels[at]
}

func oweAJoin(t *testing.T, s *Store, from int) SearchIndexLevels {
	t.Helper()
	const segments = 9
	seedSearchItemsExec(t, s, "no join by the writes below", `alter index `+compactedIndex+` set (compaction = 'manual')`)
	for n := from; n < from+segments; n++ {
		seedSearchItemsExec(t, s, "a message", `
			insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('message', $1, now(), 'message', $1, $2, to_tsvector('english', $2))`,
			fmt.Sprintf("joined-%d", n), fmt.Sprintf("message %d alpha beta gamma", n))
		seedSearchItemsExec(t, s, "its segment", `select bm25_spill_index('`+compactedIndex+`')`)
	}
	seedSearchItemsExec(t, s, "the option as the store builds it", `alter index `+compactedIndex+` reset (compaction)`)
	levels := compactionLevels(t, s)
	if !levels.Owing || levels.Levels[0] < segments {
		t.Fatalf("after %d spills %s reads %+v, want them all at level 0 and a join owed", segments, compactedIndex, levels)
	}
	return levels
}

// The two limits of a step hold only between two others. A step that waits less long than the
// longest write gives the lock up before a write that holds it ends, and a step that runs longer
// than a concurrent index build waits makes that build fail.
func TestAStepOutwaitsTheLongestWriteAndEndsBeforeAConcurrentBuildGivesUp(t *testing.T) {
	t.Parallel()
	if SearchIndexStepLockTimeout <= RoleStatementTimeout {
		t.Errorf("a step waits %s for a lock that a write can hold for %s", SearchIndexStepLockTimeout, RoleStatementTimeout)
	}
	if room := pgmigrate.IndexBuildLockTimeout - SearchIndexStepTimeout; room < 30*time.Second {
		t.Errorf("a step runs up to %s, and a concurrent index build that waits for it gives up after %s: %s is no room for a cut-off step's clean-up",
			SearchIndexStepTimeout, pgmigrate.IndexBuildLockTimeout, room)
	}
}

// While a step's transaction stands, it holds the key of the steps and no other advisory lock, so
// the worker of another process takes the search items lock and writes. Its session gives up a wait
// for a lock after 2 s.
//
// Negative control: a step that takes the search items lock makes the worker's batch fail.
func TestAWorkerBatchWritesWhileAStepsTransactionStands(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsProject(t, s)
	seedSearchItemsIssue(t, s, 1, "The comment's issue")
	drainSearchItems(t, s)
	before := oweAJoin(t, s, 0)
	seedSearchItemsExec(t, s, "a comment for the worker", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'written beside a step')`, searchItemsAlice)
	worker, _ := singleConnection(t, s)
	if _, err := worker.Pool.Exec(ctx, `set lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) error {
		held, err := pgx.CollectRows(connectedRows(t, s, `
			select (classid::bigint << 32) | objid::bigint from pg_locks
			 where locktype = 'advisory' and granted and pid = $1`, tx.Conn().PgConn().PID()), pgx.RowTo[int64])
		if err != nil || !slices.Equal(held, []int64{advisorystore.SearchIndexCompactionKey}) {
			return fmt.Errorf("the step holds the advisory locks %#x (%v), want its own key %#x alone", held, err, advisorystore.SearchIndexCompactionKey)
		}
		if taken, _, holds, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || !holds || taken != 1 {
			return fmt.Errorf("the worker's batch beside the step took %d rows, held its lease %v and answered %v, want 1 row under the lease", taken, holds, err)
		}
		return nil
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

func commentsOf(rows map[searchItemKey]searchItemRow) map[searchItemKey]searchItemRow {
	comments := map[searchItemKey]searchItemRow{}
	for key, row := range rows {
		if key.kind == "comment" {
			comments[key] = row
		}
	}
	return comments
}

func connectedRows(t *testing.T, s *Store, query string, args ...any) pgx.Rows {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := connectForTest(t, ctx, s).Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return rows
}

// Two processes never join at once: a step that finds the key of the steps held joins nothing, and
// joins once it is free.
//
// Negative control: a step that does not try the key joins beside the other one.
func TestAStepThatFindsAnotherProcesssStepJoinsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	before := oweAJoin(t, s, 0)
	other, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if held, err := advisorystore.TrySearchIndexCompaction().Try(ctx, other); err != nil || !held {
		t.Fatalf("take the key as another process's step does: held %v, %v", held, err)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); !errors.Is(err, ErrSearchIndexStepHeld) {
		t.Fatalf("the step beside another one answered %+v, %v, want %v", step, err, ErrSearchIndexStepHeld)
	}
	if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
		t.Fatalf("the refused step moved the segments from %v to %v", before.Levels, after.Levels)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Fatalf("once the key was free the step answered %+v, %v, want a join", step, err)
	}
}

// A step runs under its own limits and its own name, and its connection goes back to the pool with
// what it had. It writes no row of any table, which is what lets a read that waits for open writers
// of events pass over it (textVersionsOpenWritersQuery): a row of the test's own shows that the
// count sees one.
//
// Negative controls: a step that sets no statement_timeout reads the session's; a step that writes
// a row counts 1.
func TestAStepHasItsOwnLimitsAndNameAndWritesNoRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrated := openTestStore(t)
	oweAJoin(t, migrated, 0)
	s, _ := singleConnection(t, migrated)
	const settings = `select current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('application_name')`
	const writtenRows = `select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0)::bigint from pg_stat_xact_all_tables`
	type bounds struct{ statement, lock, name string }
	var before, inside, after bounds
	if err := s.Pool.QueryRow(ctx, settings).Scan(&before.statement, &before.lock, &before.name); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, settings).Scan(&inside.statement, &inside.lock, &inside.name); err != nil {
			return err
		}
		var written, witness int64
		if err := tx.QueryRow(ctx, writtenRows).Scan(&written); err != nil || written != 0 {
			return fmt.Errorf("the step's transaction wrote %d rows (%v), want none", written, err)
		}
		if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('comment', 'witness')`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, writtenRows).Scan(&witness); err != nil || witness != 1 {
			return fmt.Errorf("control: after one insert the transaction counts %d rows (%v), want 1", witness, err)
		}
		return nil
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Fatalf("the step answered %+v, %v, want a join", step, err)
	}
	if err := s.Pool.QueryRow(ctx, settings).Scan(&after.statement, &after.lock, &after.name); err != nil {
		t.Fatal(err)
	}
	if want := (bounds{"4min", "40s", SearchIndexStepApplicationName}); inside != want {
		t.Errorf("the step ran under %+v, want %+v", inside, want)
	}
	if after != before || after.name == inside.name {
		t.Errorf("after the step its connection holds %+v, want what it held before it, %+v", after, before)
	}
}

// A step that its limits end says whether it lost a join: at its statement_timeout, and at a lock
// it waited for after it had worked, it did, and at a lock it waited for from its start it did not.
// A stand-in for bm25_compact_step, first on the store's search_path, takes a known time and waits
// for a lock the test holds.
func TestAStepThatALimitEndsSaysWhetherItLostItsJoin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		body                 string
		statement, lockLimit time.Duration
		want                 error
	}{
		{"its statement_timeout", `perform pg_sleep(60)`, 200 * time.Millisecond, time.Minute, ErrSearchIndexStepCut},
		{"a lock after its work", `perform pg_sleep(1); perform pg_advisory_xact_lock(4711)`, time.Minute, 2 * time.Second, ErrSearchIndexStepCut},
		{"a lock from its start", `perform pg_advisory_xact_lock(4711)`, time.Minute, 2 * time.Second, ErrSearchIndexStepBusy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
			})
			before := compactionLevels(t, s)
			seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
			seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_compact_step(regclass) returns boolean
				language plpgsql as 'begin `+row.body+`; return true; end'`)
			holder, err := connectForTest(t, ctx, s).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(4711)`); err != nil {
				t.Fatal(err)
			}
			s.SearchIndexStepTimeout, s.SearchIndexStepLockTimeout = row.statement, row.lockLimit
			step, err := s.CompactSearchIndex(ctx, compactedIndex)
			if !errors.Is(err, row.want) || step.Ran || !slices.Equal(step.LevelsBefore, before.Levels) {
				t.Fatalf("the step answered %+v, %v, want %v over %v", step, err, row.want, before.Levels)
			}
			if lost := errors.Is(err, ErrSearchIndexStepCut); lost && !slices.Equal(step.Levels, before.Levels) {
				t.Errorf("the step that was cut off says it left %v, want %v", step.Levels, before.Levels)
			}
		})
	}
}

// A search at a past time is answered for a time after a running step began, since a step writes no
// event. Any other open transaction of the same role still ends the reach at its own start: it may
// write an event that carries that time.
//
// Negative control: a query that does not leave the step out answers the step's start, and the
// first cut is refused.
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
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) error {
		reached = true
		start, cut := justAfter(tx)
		if _, err := s.TextVersionsAt(ctx, cut); err != nil {
			t.Errorf("a cut after the step began at %s: %v", start, err)
		}
		for _, privilege := range []string{"INSERT", "UPDATE"} {
			var oldest *time.Time
			var hidden bool
			if err := s.Pool.QueryRow(ctx, textVersionsOpenWritersQuery, privilege).Scan(&oldest, &hidden); err != nil || hidden || oldest != nil && !oldest.After(start) {
				t.Errorf("with %s the oldest open writer began at %v (hidden %v, %v), want none as old as the step's %s", privilege, oldest, hidden, err, start)
			}
		}
		return nil
	}
	if _, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !reached {
		t.Fatalf("the step: %v (its transaction was read: %v)", err, reached)
	}

	writer, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start, cut := justAfter(writer)
	var refusal *TextVersionsNotReachedError
	if _, err := s.TextVersionsAt(ctx, cut); !errors.As(err, &refusal) || refusal.Reach.After(start) {
		t.Errorf("a cut after another transaction began at %s answered %v, want a refusal that reaches no further than that start", start, err)
	}
}

// A step that waits while a write joins segments gets the lock when that write is ended, and before
// the next write that spills can try for it: PostgreSQL gives the lock to the waiter as the holder
// lets it go. So the next write passes over the join and commits while the step makes it.
//
// Negative control: a step that has given up its wait by then leaves the lock free, no step holds
// it, and the next write makes the join itself.
func TestAWaitingStepTakesTheJoinOverFromAWriteThatIsEnded(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	requireSuperuser(t, s)
	const index = "handed_over_bm25"
	seedSearchItemsExec(t, s, "a table of its own", `create table handed_over (text text not null)`)
	seedSearchItemsExec(t, s, "its index", `create index `+index+` on handed_over using bm25 (text) with (text_config = 'pg_catalog.english', compaction = 'manual')`)
	for range 8 {
		seedSearchItemsExec(t, s, "rows of words that no other row holds", `
			insert into handed_over select string_agg(gen_random_uuid()::text, ' ') from generate_series(1, 2000) as r, generate_series(1, 40) group by r`)
		seedSearchItemsExec(t, s, "their segment", `select bm25_spill_index('`+index+`')`)
	}
	seedSearchItemsExec(t, s, "joins by writes", `alter index `+index+` reset (compaction)`)
	writer := connectForTest(t, ctx, s)
	if _, err := writer.Exec(ctx, `set pg_textsearch.memtable_pages_threshold = 1`); err != nil {
		t.Fatal(err)
	}
	write := func() error {
		_, err := writer.Exec(ctx, `insert into handed_over values ('a write that spills')`)
		return err
	}
	joining := func(where string) bool {
		t.Helper()
		var holds bool
		if err := s.Pool.QueryRow(ctx, `select exists (
			select from pg_locks l join pg_stat_activity a on a.pid = l.pid
			 where l.locktype = 'object' and l.classid = 'pg_am'::regclass and l.objsubid = 3 and l.objid = $1::text::regclass
			   and `+where+`)`, index).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds
	}
	const step = `a.application_name = '` + SearchIndexStepApplicationName + `'`

	ended := make(chan error, 1)
	go func() { ended <- write() }()
	testwait.Eventually(t, "the write to join segments", func() bool { return joining(`l.granted and not ` + step) })
	type answer struct {
		step SearchIndexStep
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		joined, err := s.CompactSearchIndex(ctx, index)
		answered <- answer{joined, err}
	}()
	testwait.Eventually(t, "the step to wait behind the write", func() bool { return joining(`not l.granted and ` + step) })
	seedSearchItemsExec(t, s, "the end of the write", `select pg_cancel_backend($1)`, writer.PgConn().PID())
	if err := testwait.Receive(t, "the write to end", ended); err == nil {
		t.Fatal("the write ended by itself before it was cancelled, so nothing was handed over")
	}
	if !joining(`l.granted and ` + step) {
		t.Error("once the write was ended the waiting step does not hold the lock of the joins")
	}
	started := time.Now()
	if err := write(); err != nil {
		t.Errorf("the write beside the step: %v", err)
	}
	wrote, stillJoins := time.Since(started), joining(`l.granted and `+step)
	joined := testwait.Receive(t, "the step to join", answered)
	if joined.err != nil || !joined.step.Ran {
		t.Fatalf("the step answered %+v, %v, want the join", joined.step, joined.err)
	}
	t.Logf("the step took %s; the write beside it took %s, and the step was still joining: %v", joined.step.Took, wrote, stillJoins)
	if !stillJoins {
		t.Error("the step had ended before the write beside it did, so the write shows nothing")
	}
}
