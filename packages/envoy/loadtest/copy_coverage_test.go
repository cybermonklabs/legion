package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// coverageIssues is more than a batch of the refresh, so a copy of it at multiple 2 has three batches.
const coverageIssues = copyCoverageBatch + 20

func openCoverageCopy(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-coverage-source", Fill: func(ctx context.Context, database *store.Store) error {
		return writeManyIssues(t, ctx, database, coverageIssues)
	}})
}

func coverageLines(t *testing.T, q store.Queryer, sql string, args ...any) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return lines
}

// TestACopyStoppedBetweenTwoCoverageBatchesGoesOnBehindTheFirst stops a copy as its second batch ends,
// and runs it again. A row written between the two runs, in a table that the rebuild empties before the
// first batch, is still there afterwards, and each step that the first run marked keeps its time.
func TestACopyStoppedBetweenTwoCoverageBatchesGoesOnBehindTheFirst(t *testing.T) {
	t.Parallel()
	opts := copyOptions{CopyID: "coverage-stop", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
	run := func(database *store.Store) error {
		_, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts)
		return err
	}
	whole, stopped := openCoverageCopy(t), openCoverageCopy(t)
	ended := make(chan error, 1)
	go func() { ended <- run(whole) }()
	wholeEnd := sync.OnceValue(func() error { return <-ended })
	t.Cleanup(func() { _ = wholeEnd() })

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := stopped.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := (copyProgress{pool: stopped.Pool, copyID: opts.CopyID}).ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	exec(fmt.Sprintf(`alter table public.loadtest_copy_progress add constraint loadtest_stop
		check (step <> '%s' or (record->>'issues')::integer <= %d)`, copyStepCoverageAt, copyCoverageBatch))
	if err := run(stopped); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		t.Fatalf("the copy to stop as its second batch ends ended with %v", err)
	}
	exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
	const marks = `select format('%s %s %s %s', step, table_name, replica, done_at) from public.loadtest_copy_progress where step <> $1 order by 1`
	marked := coverageLines(t, stopped.Pool, marks, copyStepCoverageAt)
	began := coverageLines(t, stopped.Pool, `select record->>'started_at' from public.loadtest_copy_progress where step = $1`, copyStepCoverageAt)
	exec(`insert into dpop_proofs (jti, htu, expires_at) values ('between', 'https://dispatch.test', now() + interval '1 year')`)
	var again time.Time
	if err := stopped.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&again); err != nil {
		t.Fatal(err)
	}

	if err := run(stopped); err != nil {
		t.Fatalf("the second start: %v", err)
	}
	if kept := countTable(t, t.Context(), stopped.Pool, "dpop_proofs"); kept != 1 {
		t.Errorf("the second start emptied the tables again: dpop_proofs holds %d rows, want the 1 written after the stop", kept)
	}
	exec(`delete from dpop_proofs`)
	after := coverageLines(t, stopped.Pool, marks, copyStepCoverageAt)
	for _, mark := range marked {
		if !slices.Contains(after, mark) {
			t.Errorf("the second start did the step %q again", mark)
		}
	}
	var started, done time.Time
	var issues int
	if err := stopped.Pool.QueryRow(t.Context(), `select (record->>'started_at')::timestamptz, done_at, (record->>'issues')::integer
		from public.loadtest_copy_progress where step = 'coverage'`).Scan(&started, &done, &issues); err != nil {
		t.Fatal(err)
	}
	if first, err := time.Parse(time.RFC3339Nano, strings.Join(began, "")); err != nil || !started.Equal(first) || !done.After(again) || issues != 2*coverageIssues {
		t.Errorf("the refresh is recorded from %s to %s over %d issues, want from %q, before the stop, to an end after the second start at %s, over %d",
			started, done, issues, began, again, 2*coverageIssues)
	}
	requireCoverageRefreshed(t, stopped)
	if err := wholeEnd(); err != nil {
		t.Fatalf("the copy without a stop: %v", err)
	}
	for _, same := range []struct{ name, sql string }{
		{"coverage of the issues", `select format('%s %s %s %s %s', key, has_text, matched, model, dead) from search_coverage_issues order by key`},
		{"coverage counts to apply", `select format('%s %s %s %s %s', kind, model, matched, dead, sum(items)) from search_coverage_deltas
			group by kind, model, matched, dead having sum(items) <> 0 order by 1`},
		{"steps", `select format('%s %s %s', step, table_name, replica) from public.loadtest_copy_progress order by 1`},
	} {
		if got, want := coverageLines(t, stopped.Pool, same.sql), coverageLines(t, whole.Pool, same.sql); !slices.Equal(got, want) {
			t.Errorf("the %s after the stop are\n%s\nwant those without a stop\n%s", same.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	for _, table := range coverageLines(t, whole.Pool, `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') order by 1`) {
		if got, want := countTable(t, t.Context(), stopped.Pool, table), countTable(t, t.Context(), whole.Pool, table); got != want {
			t.Errorf("%s holds %d rows after the stop, and %d without one", table, got, want)
		}
	}

	if _, err := whole.Pool.Exec(t.Context(), `delete from public.loadtest_copy_progress where step = any($1)`, []string{copyStepSettle, copyStepCoverageAt}); err != nil {
		t.Fatal(err)
	}
	if err := checkCopyComplete(t.Context(), whole, opts.CopyID, newLogger("copy")); err != nil {
		t.Errorf("a copy whose rebuild was one step is not complete: %v", err)
	}
}

// requireCoverageRefreshed refreshes each issue once more. The refresh writes a row only where it changes.
func requireCoverageRefreshed(t *testing.T, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), `select search_coverage_issue_refresh(key) from issues order by key`); err != nil {
		t.Fatal(err)
	}
	if stale := coverageLines(t, tx, `select key from search_coverage_issues where xmin = pg_current_xact_id()::xid order by key`); len(stale) > 0 {
		t.Errorf("the copy left the coverage of %d issues as it was before the refresh: %s", len(stale), strings.Join(stale, " "))
	}
}

// copyLocks reads the locks of each transaction as it commits, and keeps the most for each step. The step
// of a transaction is the last one that it marks. One that marks none has its first statement's name.
type copyLocks struct {
	mu   sync.Mutex
	open map[*pgx.Conn]string
	most map[string]copyLockCount
	err  error
}

type copyLockCount struct{ advisory, all int }

func (l *copyLocks) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	step, begun := l.open[conn]
	switch {
	case strings.HasPrefix(data.SQL, "begin"):
		l.open[conn] = ""
	case strings.HasPrefix(data.SQL, "rollback"):
		delete(l.open, conn)
	case begun && strings.HasPrefix(strings.TrimSpace(data.SQL), "insert into public.loadtest_copy_progress"):
		l.open[conn] = data.Args[1].(string)
	case begun && step == "" && data.SQL != "commit":
		words := strings.Fields(data.SQL)
		l.open[conn] = "- " + strings.Join(words[:min(len(words), 6)], " ")
	}
	l.mu.Unlock()
	if data.SQL != "commit" {
		return ctx
	}
	var held copyLockCount
	err := conn.QueryRow(ctx, `select count(*) filter (where locktype = 'advisory'), count(*) from pg_locks
		where pid = pg_backend_pid() and not fastpath`).Scan(&held.advisory, &held.all)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.err = err
	}
	step = l.open[conn]
	delete(l.open, conn)
	most := l.most[step]
	l.most[step] = copyLockCount{advisory: max(most.advisory, held.advisory), all: max(most.all, held.all)}
	return ctx
}

func (l *copyLocks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestNoStepOfTheCopyLocksEachIssueOfEachReplica copies one source at multiples 1 and 2. A step that takes
// a lock for each issue of the copy, in one transaction, holds a source's worth more at multiple 2. The
// replicate step alone may: it writes one replica at a time, so more replicas add no lock. The scrub locks
// each issue whose title it changes, those of the private project, before there is a replica.
func TestNoStepOfTheCopyLocksEachIssueOfEachReplica(t *testing.T) {
	t.Parallel()
	held := make([]map[string]copyLockCount, 2)
	if !t.Run("copy", func(t *testing.T) {
		for i := range held {
			t.Run(fmt.Sprintf("at multiple %d", i+1), func(t *testing.T) {
				t.Parallel()
				database := openCoverageCopy(t)
				if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SHUT'`); err != nil {
					t.Fatal(err)
				}
				locks := &copyLocks{open: map[*pgx.Conn]string{}, most: map[string]copyLockCount{}}
				if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, storetest.TracedStore(t, database, locks)), copyOptions{
					CopyID: "locks", Multiple: i + 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
				}); err != nil {
					t.Fatal(err)
				}
				if locks.err != nil {
					t.Fatal(locks.err)
				}
				held[i] = locks.most
			})
		}
	}) {
		t.FailNow()
	}
	steps := maps.Clone(held[0])
	maps.Copy(steps, held[1])
	var table strings.Builder
	for _, step := range slices.Sorted(maps.Keys(steps)) {
		once, twice := held[0][step], held[1][step]
		fmt.Fprintf(&table, "%6d %6d | %6d %6d | %s\n", once.advisory, once.all, twice.advisory, twice.all, step)
		if !strings.HasPrefix(step, copyStepReplicate) && twice.advisory-once.advisory >= coverageIssues/2 {
			t.Errorf("one transaction of the step %q holds %d advisory locks at multiple 1 and %d at multiple 2, for a source of %d issues", step, once.advisory, twice.advisory, coverageIssues)
		}
	}
	t.Logf("advisory locks and all locks of one transaction, at multiples 1 and 2, of %d issues:\n%s", coverageIssues, table.String())
	for _, step := range []string{copyStepIssueHashes, copyStepReplicate, copyStepRebuild} {
		if _, seen := held[1][step]; !seen {
			t.Errorf("the count saw no transaction of the step %q", step)
		}
	}
}
