package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/lockwaittest"
)

// issueListTimesVersion is the migration that creates issue_list_times, its trigger and its fill.
const issueListTimesVersion = 20261220171500

// issueListTimesMismatches counts the issues whose row of issue_list_times is missing or holds
// another updated_at or closed_at, and the rows of issue_list_times whose issue is gone.
func issueListTimesMismatches(t *testing.T, ctx context.Context, s *Store) int {
	t.Helper()
	var n int
	if err := s.Pool.QueryRow(ctx, `
		select count(*)::int
		from issues i full join issue_list_times l on l.key = i.key
		where i.key is null or l.key is null or l.updated_at <> i.updated_at or l.closed_at is distinct from i.closed_at`).Scan(&n); err != nil {
		t.Fatalf("compare issue_list_times with issues: %v", err)
	}
	return n
}

// seedIssueListTimesProjects writes the projects PA and PB, and in PA one issue for each key with
// its own updated_at, the first of them closed.
func seedIssueListTimesProjects(t *testing.T, ctx context.Context, s *Store, keys ...string) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		values ('PA', 'Project A', 'alice'), ('PB', 'Project B', 'alice')`); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	for n, key := range keys {
		if _, err := s.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank, updated_at, status, closed_at)
			values ($1, 'PA', $2, $1, '{"kind":"user","id":"alice"}', $3, now() - make_interval(days => $2),
			        case when $2 = 1 then 'done' else 'todo' end, case when $2 = 1 then now() - make_interval(days => $2) end)`,
			key, n+1, "r"+key); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

// TestTheIssueListTimesTriggerKeepsOneRowAtEachIssuesTimes holds the trigger of 20261220171500 to
// its contract: an insert writes the issue's row; an update that changes neither updated_at,
// closed_at nor key writes nothing; an update of updated_at, and one of closed_at alone, moves the
// row with it; a close and a reopen move both times; and a delete removes the row. After each step
// every issue has exactly its own row.
//
// No move of an issue to another project changes its key: issue_resolved, which a trigger fills
// for every issue, references issues (key) with no on update cascade, so the schema refuses the
// change. The trigger keeps one row through a key change all the same: with the issue's
// issue_resolved row deleted, the move leaves exactly one row, under the new key, at the issue's
// times.
func TestTheIssueListTimesTriggerKeepsOneRowAtEachIssuesTimes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, latestVersion)
	seedIssueListTimesProjects(t, ctx, s, "PA-1", "PA-2")
	if n := issueListTimesMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after two inserts %d issues or rows of issue_list_times disagree", n)
	}

	rowVersion := func(key string) string {
		t.Helper()
		var xmin string
		if err := s.Pool.QueryRow(ctx, `select xmin::text from issue_list_times where key = $1`, key).Scan(&xmin); err != nil {
			t.Fatalf("read the row of %s in issue_list_times: %v", key, err)
		}
		return xmin
	}
	before := rowVersion("PA-1")
	if _, err := s.Pool.Exec(ctx, `update issues set title = 'retitled' where key = 'PA-1'`); err != nil {
		t.Fatalf("retitle PA-1: %v", err)
	}
	if after := rowVersion("PA-1"); after != before {
		t.Fatalf("an update that changes neither time nor key rewrote the row of PA-1 (xmin %s, then %s)", before, after)
	}

	for _, step := range []struct{ name, statement string }{
		{"an update of updated_at", `update issues set updated_at = updated_at + interval '1 hour' where key = 'PA-1'`},
		{"an update of closed_at alone", `update issues set closed_at = closed_at + interval '1 hour' where key = 'PA-1'`},
		{"a reopen", `update issues set status = 'todo', closed_at = null, updated_at = now() where key = 'PA-1'`},
		{"a close", `update issues set status = 'done', closed_at = now(), updated_at = now() where key = 'PA-2'`},
	} {
		if _, err := s.Pool.Exec(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if n := issueListTimesMismatches(t, ctx, s); n != 0 {
			t.Fatalf("after %s %d issues or rows of issue_list_times disagree", step.name, n)
		}
	}

	move := `update issues set key = 'PB-1', project_key = 'PB', number = 1, updated_at = now() where key = 'PA-2'`
	if _, err := s.Pool.Exec(ctx, move); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Fatalf("move PA-2 to PB-1 while issue_resolved holds its row = %v, want the foreign key's refusal (SQLSTATE %s)", err, pgerrcode.ForeignKeyViolation)
	}
	if _, err := s.Pool.Exec(ctx, `delete from issue_resolved where issue_key = 'PA-2'`); err != nil {
		t.Fatalf("delete the issue_resolved row of PA-2: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, move); err != nil {
		t.Fatalf("move PA-2 to PB-1: %v", err)
	}
	var rows int
	if err := s.Pool.QueryRow(ctx, `
		select count(*)::int from issue_list_times where key in ('PA-2', 'PB-1')`).Scan(&rows); err != nil {
		t.Fatalf("read the moved issue's rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the issue moved from PA-2 to PB-1 has %d rows in issue_list_times, want 1", rows)
	}
	if n := issueListTimesMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after the move %d issues or rows of issue_list_times disagree", n)
	}

	if _, err := s.Pool.Exec(ctx, `delete from issues where key = 'PB-1'`); err != nil {
		t.Fatalf("delete PB-1: %v", err)
	}
	if n := issueListTimesMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after a delete %d issues or rows of issue_list_times disagree", n)
	}
}

// TestTheIssueListTimesMigrationFillsEveryIssueStoredBeforeIt: issues written on a database
// migrated through the version before 20261220171500, one of them closed, each have their row, at
// their updated_at and closed_at, once 20261220171500 applies.
func TestTheIssueListTimesMigrationFillsEveryIssueStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, issueListTimesVersion-1)
	seedIssueListTimesProjects(t, ctx, s, "PA-1", "PA-2", "PA-3")
	migrateThrough(t, s, issueListTimesVersion)
	var rows, closed int
	if err := s.Pool.QueryRow(ctx, `select count(*)::int, count(closed_at)::int from issue_list_times`).Scan(&rows, &closed); err != nil {
		t.Fatalf("count issue_list_times: %v", err)
	}
	if rows != 3 || closed != 1 {
		t.Fatalf("issue_list_times holds %d rows, %d of them closed, after the migration; want one for each of the 3 issues, 1 closed", rows, closed)
	}
	if n := issueListTimesMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after the migration %d issues or rows of issue_list_times disagree", n)
	}
}

// TestRefillIssueListTimesWritesBackWhatNoTriggerWrote holds RefillIssueListTimes to its contract
// over writes of issues that fired no trigger of issue_list_times (both disabled): an update of
// updated_at, a close, a reopen and an insert, beside a row whose key no issue holds (written with
// the foreign key dropped, as a delete under session_replication_role = replica leaves one). While
// another transaction holds an uncommitted write of issues, the refill waits for its lock; once
// that write commits, the refill deletes the orphan row and writes the three rows the triggers
// missed, and leaves the row the committed write's trigger already wrote, so every issue then has
// exactly its own row. A second refill of a table that kept up writes nothing.
//
// Base verdict: fails at the base commit, which has no RefillIssueListTimes, so the test does not
// compile.
func TestRefillIssueListTimesWritesBackWhatNoTriggerWrote(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, latestVersion)
	seedIssueListTimesProjects(t, ctx, s, "PA-1", "PA-2", "PA-3")
	for _, statement := range []string{
		`alter table issues disable trigger issues_issue_list_times_insert, disable trigger issues_issue_list_times_update`,
		`update issues set updated_at = updated_at + interval '1 hour' where key = 'PA-2'`,
		`update issues set status = 'done', closed_at = now(), updated_at = now() where key = 'PA-3'`,
		`update issues set status = 'todo', closed_at = null, updated_at = now() where key = 'PA-1'`,
		`insert into issues (key, project_key, number, title, created_by, rank, updated_at, status)
		 values ('PA-4', 'PA', 4, 'PA-4', '{"kind":"user","id":"alice"}', 'rPA-4', now(), 'todo')`,
		`alter table issues enable trigger issues_issue_list_times_insert, enable trigger issues_issue_list_times_update`,
		`alter table issue_list_times drop constraint issue_list_times_key_fkey`,
		`insert into issue_list_times (key, updated_at) values ('PA-9', now())`,
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if n := issueListTimesMismatches(t, ctx, s); n != 5 {
		t.Fatalf("before the refill %d issues or rows of issue_list_times disagree, want 5: PA-1, PA-2, PA-3, PA-4 and the orphan PA-9", n)
	}

	writer, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the concurrent write: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `update issues set updated_at = now() + interval '1 day' where key = 'PA-2'`); err != nil {
		t.Fatalf("the concurrent write of PA-2: %v", err)
	}
	type outcome struct {
		refill IssueListTimesRefill
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		refill, err := s.RefillIssueListTimes(ctx)
		done <- outcome{refill, err}
	}()
	waiting := false
	for range 100 {
		if err := s.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("relation")+` and query = $1)`, issueListTimesLockStatement).Scan(&waiting); err != nil {
			t.Fatalf("read whether the refill waits: %v", err)
		}
		if waiting {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("the refill ended (%+v, %v) while another transaction held an uncommitted write of issues", got.refill, got.err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !waiting {
		t.Fatal("the refill did not wait for the lock on issues while another transaction held an uncommitted write")
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the concurrent write: %v", err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("refill: %v", got.err)
	}
	if want := (IssueListTimesRefill{Deleted: 1, Written: 3}); got.refill != want {
		t.Errorf("the refill wrote %+v, want %+v: the orphan deleted, and PA-1, PA-3 and PA-4 written while the committed write's trigger kept PA-2", got.refill, want)
	}
	if n := issueListTimesMismatches(t, ctx, s); n != 0 {
		t.Fatalf("after the refill %d issues or rows of issue_list_times disagree", n)
	}
	again, err := s.RefillIssueListTimes(ctx)
	if err != nil {
		t.Fatalf("second refill: %v", err)
	}
	if again != (IssueListTimesRefill{}) {
		t.Errorf("a refill of a table that kept up wrote %+v, want nothing", again)
	}
}
