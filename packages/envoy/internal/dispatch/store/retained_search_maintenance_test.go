package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func retainedSearchIssue(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('RETAIN', 'Retained search', 'carol')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('RETAIN-1', 'RETAIN', 1, 'Astrolabe survey', '{"kind":"user","id":"carol"}', 'U')`)
}

func retainedSearchBegin(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func retainedSearchWaitPID(t *testing.T, database *Store, holder, waiter int32, ended <-chan error) {
	t.Helper()
	testwait.Eventually(t, "the refresh to wait behind the held transaction", func() bool {
		select {
		case err := <-ended:
			t.Fatalf("the refresh ended before its serialization hold: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select $1 = any(pg_blocking_pids($2))`, holder, waiter).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
}

func TestRetainedCoverageRefreshRequiresPresentIssueWithoutPlaceholder(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create function reject_absent_coverage_insert() returns trigger language plpgsql as $$
		begin
			if not exists (select from issues where key = new.key) then
				raise exception 'absent issue placeholder';
			end if;
			return new;
		end $$`)
	changeRow(t, database, `create trigger absent_coverage_insert before insert on search_coverage_issues
		for each row execute function reject_absent_coverage_insert()`)
	changeRow(t, database, `select search_coverage_issue_refresh('MISSING-1')`)
	var rows, deltas int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from search_coverage_issues),
		(select count(*) from search_coverage_deltas where kind = 'issue')`).Scan(&rows, &deltas); err != nil || rows != 0 || deltas != 0 {
		t.Fatalf("missing refresh leaves rows=%d deltas=%d (%v), want 0, 0", rows, deltas, err)
	}
	retainedSearchIssue(t, database)
	var project string
	var hasText bool
	if err := database.Pool.QueryRow(t.Context(), `select project_key, has_text from search_coverage_issues where key = 'RETAIN-1'`).Scan(&project, &hasText); err != nil || project != "RETAIN" || !hasText {
		t.Fatalf("live refresh project=%q has_text=%t (%v)", project, hasText, err)
	}
	changeRow(t, database, `drop trigger absent_coverage_insert on search_coverage_issues`)
	if err := database.Pool.QueryRow(t.Context(), `insert into search_coverage_issues
		(key, has_text, matched, model, dead, waited_since, inputs)
		values ('MISSING-1', false, false, '', false, now(), '') returning project_key`).Scan(&project); err != nil || project != NobodyTarget {
		t.Fatalf("new coverage of an issue that nobody stores is in the project %q (%v), want %q", project, err, NobodyTarget)
	}
}

func TestRetainedCoverageRefreshResnapshotsAfterConcurrentInputCommit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedSearchIssue(t, database)
	first := retainedSearchBegin(t, database)
	second := retainedSearchBegin(t, database)
	var holder, waiter int32
	if err := first.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if err := second.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&waiter); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(t.Context(), `update issues set title = 'Committed resnapshot title' where key = 'RETAIN-1'`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := second.Exec(t.Context(), `select search_coverage_issue_refresh('RETAIN-1')`)
		ended <- err
	}()
	retainedSearchWaitPID(t, database, holder, waiter, ended)
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the refresh after the input commit", ended); err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var current bool
	if err := database.Pool.QueryRow(t.Context(), `select right(inputs, length('Committed resnapshot title')) = 'Committed resnapshot title'
		from search_coverage_issues where key = 'RETAIN-1'`).Scan(&current); err != nil || !current {
		t.Fatalf("post-wait input snapshot current=%t (%v)", current, err)
	}
}

func TestRetainedCoverageRefreshBesideDeleteCleansStateAndCommittedDeltas(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedSearchIssue(t, database)
	first := retainedSearchBegin(t, database)
	second := retainedSearchBegin(t, database)
	var holder, waiter int32
	if err := first.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if err := second.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&waiter); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(t.Context(), `select search_coverage_issue_refresh('RETAIN-1')`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := second.Exec(t.Context(), `delete from issues where key = 'RETAIN-1'`)
		ended <- err
	}()
	retainedSearchWaitPID(t, database, holder, waiter, ended)
	if _, err := first.Exec(t.Context(), `select search_coverage_issue_refresh('RETAIN-1')`); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the issue deletion after the refresh commit", ended); err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var rows, balance int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from search_coverage_issues where key = 'RETAIN-1'),
		coalesce((select sum(items) from search_coverage_deltas where kind = 'issue'), 0)`).Scan(&rows, &balance); err != nil || rows != 0 || balance != 0 {
		t.Fatalf("committed cleanup rows=%d delta balance=%d (%v), want 0, 0", rows, balance, err)
	}
}
