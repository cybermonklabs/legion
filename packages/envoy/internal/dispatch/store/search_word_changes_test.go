package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const wordCountsTotalsQuery = `
	select project_key, '', items from search_word_projects where project_key = any($1) and items <> 0
	union all
	select project_key, word, items from search_word_counts where project_key = any($1) and items <> 0`

func requireWordCountTotalsEqualTheirRows(t *testing.T, store *Store, step string, projects ...string) {
	t.Helper()
	requireWordCountsOf(t, store, wordCountsTotalsQuery, step, projects...)
}

func applyWordCountChanges(t *testing.T, store *Store) {
	t.Helper()
	if err := store.ApplySearchWordChanges(context.Background()); err != nil {
		t.Fatalf("add the open changes to the totals: %v", err)
	}
}

// A recount that meets a pass waits for it, so the totals that the pass added go with the others, and it
// deletes the changes that came after the pass read. The walk then counts each row once, and it takes
// the project off the list with totals that need no further pass.
//
// Negative controls: a recount that takes no lock of the pass leaves the pass's count of beta; one
// that deletes no open change lets a later pass add gamma again; a walk that takes the project off
// before it adds its own changes leaves totals of nothing.
func TestARecountBesideAPassLeavesEachRowCountedOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDX")
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDX-1", "WORDX", "alpha beta"})
	pass, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pass: %v", err)
	}
	t.Cleanup(func() { _ = pass.Rollback(context.Background()) })
	if taken, err := applySearchWordChangesIn(ctx, pass); err != nil || taken != 1 {
		t.Fatalf("the pass took %d open changes (%v), want the one of the first row", taken, err)
	}
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDX-2", "WORDX", "alpha gamma"})
	commitOnceWaitedFor(ctx, t, store, pass, func(other *Store) error {
		return other.RecountSearchWordCounts(ctx, "WORDX")
	})
	if got := readWordCounts(t, store, wordCountsKeptQuery, []string{"WORDX"}); len(got) != 0 {
		t.Errorf("after the recount the totals and the open changes hold %v, want none", got)
	}
	if _, err := store.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	requireWordCountTotalsEqualTheirRows(t, store, "the walk", "WORDX")
	applyWordCountChanges(t, store)
	requireWordCountTotalsEqualTheirRows(t, store, "a pass after the walk", "WORDX")
}

// The worker's pass leaves the open changes until the oldest is as old as the pass's interval, and says
// how long that takes. Then it adds all of them, in as many transactions as they need. While another
// worker holds the lease it adds none.
func TestAPassOfTheSearchWordChangesWaitsForItsTurn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA")
	open := func() (rows int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select count(*) from search_word_changes`).Scan(&rows); err != nil {
			t.Fatalf("count the open changes: %v", err)
		}
		return rows
	}
	requirePass := func(step string, wantAdded, wantOpen int, atMost time.Duration) {
		t.Helper()
		added, wait, err := store.TryApplySearchWordChanges(ctx, time.Hour)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if rows := open(); added != wantAdded || rows != wantOpen || wait <= 0 || wait > atMost {
			t.Errorf("%s: the pass added %d changes, left %d and waits %v; want %d, %d and at most %v",
				step, added, rows, wait, wantAdded, wantOpen, atMost)
		}
	}
	requirePass("no open change", 0, 0, time.Hour)
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDA-1", "WORDA", "alpha"})
	requirePass("a new change", 0, 1, time.Hour)
	seedSearchItemsExec(t, store, "the change is half as old", `update search_word_changes set added_at = now() - interval '30 minutes'`)
	requirePass("a change half as old as the interval", 0, 1, 31*time.Minute)

	seedSearchItemsExec(t, store, "more changes than one transaction adds", `
		insert into search_word_changes (project_key, items, removed, words, changes, added_at)
		select 'WORDA', 1, 0, '{alpha}', '{1}', now() from generate_series(1, $1::int)`, SearchWordChangesBatch)
	seedSearchItemsExec(t, store, "the oldest change is due", `
		update search_word_changes set added_at = now() - interval '2 hours' where id = (select min(id) from search_word_changes)`)
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other worker's pass: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if held, err := duty.TryTransactionLease(ctx, holder, searchWordChangesLease); err != nil || !held {
		t.Fatalf("take the lease for the other worker: %v, %v", held, err)
	}
	requirePass("another worker holds the lease", 0, SearchWordChangesBatch+1, time.Hour)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the other worker's pass: %v", err)
	}
	requirePass("the oldest change is due", SearchWordChangesBatch+1, 0, time.Hour)
	requireWordCount(t, store, "WORDA", "alpha", SearchWordChangesBatch+1)
}

// A batch of the walk that meets a pass waits for it before it takes the search items lock, so no writer
// waits behind the two.
//
// Negative control: a batch that takes the search items lock first holds it until the pass ends.
func TestAWalksBatchWaitsForAPassWithoutTheSearchItemsLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA")
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDA-1", "WORDA", "alpha"})
	if err := store.RecountSearchWordCounts(ctx, "WORDA"); err != nil {
		t.Fatalf("list WORDA for the walk: %v", err)
	}
	pass, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pass: %v", err)
	}
	defer func() { _ = pass.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockSearchWordChanges(ctx, pass); err != nil {
		t.Fatal(err)
	}
	walked := make(chan error, 1)
	go func() {
		_, err := store.FillSearchWordCounts(ctx, map[string]int{})
		walked <- err
	}()
	testwait.Eventually(t, "the walk's batch to wait for the pass", func() bool {
		var waits bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`)`).Scan(&waits); err != nil {
			t.Fatalf("read whether the walk's batch waits: %v", err)
		}
		return waits
	})
	var free bool
	if err := pass.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`).Scan(&free); err != nil || !free {
		t.Errorf("while the walk's batch waits for the pass, the search items lock is free: %v (%v), want true", free, err)
	}
	if err := pass.Rollback(ctx); err != nil {
		t.Fatalf("end the pass: %v", err)
	}
	if err := testwait.Receive(t, "the walk to end", walked); err != nil {
		t.Fatalf("the walk: %v", err)
	}
	requireWordCountTotalsEqualTheirRows(t, store, "the walk beside a pass", "WORDA")
}

// A pass stops taking open changes once they name 200,000 words, so each of its statements ends within
// the server's limit whatever a walk left. Its next transaction takes the rest.
func TestAPassTakesNoMoreChangesOnceTheyNameManyWords(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA")
	const rows, words = 5, 80_000
	seedSearchItemsExec(t, store, "changes of many words", `
		insert into search_word_changes (project_key, items, removed, words, changes)
		select 'WORDA', 1, 0, array_agg('w' || w), array_agg(1) from generate_series(1, $1::int) r cross join generate_series(1, $2::int) w group by r`,
		rows, words)
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin one transaction of a pass: %v", err)
	}
	taken, err := applySearchWordChangesIn(ctx, tx)
	if undone := tx.Rollback(ctx); err != nil || undone != nil || taken != 3 {
		t.Fatalf("one transaction of a pass took %d changes (%v, %v), want the 3 that pass 200,000 words", taken, err, undone)
	}
	if added, _, err := store.TryApplySearchWordChanges(ctx, 0); err != nil || added != rows {
		t.Fatalf("the pass added %d changes (%v), want all %d", added, err, rows)
	}
	var atTheRows, different int
	if err := store.Pool.QueryRow(ctx, `select count(*) filter (where items = $1), count(*) from search_word_counts where project_key = 'WORDA'`, rows).
		Scan(&atTheRows, &different); err != nil || atTheRows != words || different != words {
		t.Errorf("after the pass %d of %d totals are %d (%v), want %d of %d", atTheRows, different, rows, err, words, words)
	}
	requireWordCount(t, store, "WORDA", "", rows)
}

// TestApplySearchWordChangesTakesEveryOpenRowWhateverItsAge: the rows are as old as the database's clock
// says, and that clock stands still in the build of a seeded snapshot. The rows here lie an hour ahead of
// it, more than one transaction takes, and the call adds them all.
func TestApplySearchWordChangesTakesEveryOpenRowWhateverItsAge(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA")
	const rows = 2*SearchWordChangesBatch + 1
	seedSearchItemsExec(t, store, "changes that are not old yet", `
		insert into search_word_changes (project_key, items, removed, words, changes, added_at)
		select 'WORDA', 1, 0, '{alpha}', '{1}', now() + interval '1 hour' from generate_series(1, $1::int)`, rows)
	applyWordCountChanges(t, store)
	var open int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_word_changes`).Scan(&open); err != nil || open != 0 {
		t.Errorf("after the call %d changes are open (%v), want none", open, err)
	}
	requireWordCount(t, store, "WORDA", "alpha", rows)
}

// TestApplySearchWordChangesFailsWhereAPassTakesNothing: a pass that takes no row while one is open is an
// error, and neither an end nor a loop.
func TestApplySearchWordChangesFailsWhereAPassTakesNothing(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA")
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDA-1", "WORDA", "alpha"})
	seedSearchItemsExec(t, store, "a pass that takes nothing", `
		create or replace function public.search_word_changes_apply(p_most integer) returns integer language sql as 'select 0'`)
	if err := store.ApplySearchWordChanges(testwait.Context(t)); err == nil || !strings.Contains(err.Error(), "is still open") {
		t.Errorf("the call answered %v, want an error that says that a change is still open", err)
	}
}

// The down file adds every open change to the totals before it drops them, and the old function keeps
// the totals from then on.
func TestTheDownFileOfTheSearchWordChangesKeepsTheCounts(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB")
	writeWordCountRows(t, store,
		wordCountRow{"issue", "WORDA-1", "WORDA", "alpha beta"},
		wordCountRow{"issue", "WORDB-1", "WORDB", "beta"},
	)
	if err := runDownScript(t, store, "20270102060000_search_word_changes", psqlStops); err != nil {
		t.Fatalf("run the down file: %v", err)
	}
	requireWordCountTotalsEqualTheirRows(t, store, "the down file", "WORDA", "WORDB")
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDA-2", "WORDA", "beta gamma"})
	seedSearchItemsExec(t, store, "a delete after the down file", `delete from search_items where id = 'WORDB-1'`)
	requireWordCountTotalsEqualTheirRows(t, store, "writes after the down file", "WORDA", "WORDB")
}
