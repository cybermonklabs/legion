package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// storedSortValueMigrations are the migrations of issue_resolved's copies of the list's order
// fields (INFRA-8202's stored sort values): the columns and the functions, writer 1's triggers on
// issues, writer 5's triggers on issue_last_event, writer 4's progress row, and the six indexes.
var storedSortValueMigrations = []string{
	"20261210120000_issue_resolved_values",
	"20261210120001_issue_resolved_values_trigger",
	"20261210120002_issue_last_event_issue_resolved_trigger",
	"20261210120003_issue_resolved_values_fill",
	"20261210120004_issue_resolved_priority_order",
	"20261210120005_issue_resolved_project_priority_order",
	"20261210120006_issue_resolved_status_priority_order",
	"20261210120007_issue_resolved_priority_created_order",
	"20261210120008_issue_resolved_status_last_event_order",
	"20261210120009_issue_resolved_priority_last_event_order",
}

const (
	issueResolvedValuesVersion     = 20261210120000
	issueResolvedValuesFillVersion = 20261210120003
	// storedSortValuesBase is the newest migration before the copies: a database migrated to it
	// holds issue_last_event and issue_resolved, and no copy.
	storedSortValuesBase = 20261209120003
)

// The four migrations of the copies before their indexes: the columns' catalog write is the one
// ACCESS EXCLUSIVE, on issue_resolved alone, and each trigger migration takes SHARE ROW EXCLUSIVE
// on its one table.
var issueResolvedValuesMigrationFiles = []migrationLockSpec{
	{"20261210120000_issue_resolved_values.up.sql", map[string][]string{"issue_resolved": {"AccessExclusiveLock"}},
		"set and alter table and create function", []string{"issue_resolved"}},
	{"20261210120001_issue_resolved_values_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}},
		"set and create trigger", []string{"issues"}},
	{"20261210120002_issue_last_event_issue_resolved_trigger.up.sql", map[string][]string{"issue_last_event": {"ShareRowExclusiveLock"}},
		"set and create trigger", []string{"issue_last_event"}},
	{"20261210120003_issue_resolved_values_fill.up.sql", map[string][]string{}, "", []string{"issue_resolved_values_fill"}},
}

// TestTheIssueResolvedValuesMigrationsLockOnlyTheirOwnTables holds the copies' migrations to the
// locks their headers name, read from pg_locks while a reader holds issues, issue_last_event and
// events, and to the 1-byte census, which exempts the three catalog migrations and passes the
// progress row's, which touches its own new table alone (requireMigrationsTakeNoAccessExclusiveLock).
// Negative control: a trigger on issue_last_event moved into 20261210120001 asks SHARE ROW
// EXCLUSIVE on a second table and fails the exact set of its locks.
func TestTheIssueResolvedValuesMigrationsLockOnlyTheirOwnTables(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, issueResolvedValuesVersion, issueResolvedValuesFillVersion,
		issueResolvedValuesMigrationFiles, []string{"issues", "issue_last_event", "events"})
}

// copiesThatDiffer answers each issue whose row of issue_resolved holds a copy other than its
// source - its rank, created_at, project_key and status, and its row of issue_last_event's
// last_event_id, null where it has none - and each issue with no row of issue_resolved.
func copiesThatDiffer(t *testing.T, ctx context.Context, s *Store) []string {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `
		select i.key
		from issues i
		left join issue_resolved r on r.issue_key = i.key
		left join issue_last_event l on l.key = i.key
		where r.issue_key is null
		   or (r.rank, r.created_at, r.project_key, r.status, r.last_event_id)
		      is distinct from (i.rank, i.created_at, i.project_key, i.status, l.last_event_id)
		order by i.key`)
	if err != nil {
		t.Fatalf("compare issue_resolved's copies with their sources: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues whose copies differ: %v", err)
	}
	return keys
}

// requireCopiesEqualTheirSources stops the test unless every issue's copies equal their sources.
func requireCopiesEqualTheirSources(t *testing.T, ctx context.Context, s *Store, after string) {
	t.Helper()
	if differ := copiesThatDiffer(t, ctx, s); len(differ) > 0 {
		t.Fatalf("after %s, the copies of %v differ from their sources", after, differ)
	}
}

// runCursorFillToDone runs fill over s with its migration_xid below every transaction, as api's
// bootFill does, and stops the test unless it then reads done.
func runCursorFillToDone(t *testing.T, ctx context.Context, s *Store, fill *CursorFill) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `update `+fill.Table()+` set migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("set %s's migration_xid below every transaction: %v", fill.Table(), err)
	}
	if _, err := fill.Run(ctx, s); err != nil {
		t.Fatalf("run the %s fill: %v", fill.Name(), err)
	}
	if done, err := fill.Done(ctx, s); err != nil || !done {
		t.Fatalf("the %s fill reads done = %t (%v), want done", fill.Name(), done, err)
	}
}

// seedStoredSortValueIssues writes, in project SV, a chain of issues under SV-1 with a priority
// on the root and on one child, every lifecycle status, ranks that tie, and an event on all but
// the last, as the build before the copies writes them.
func seedStoredSortValueIssues(t *testing.T, ctx context.Context, s *Store, count int) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('SV', 'Stored sort values', 'alice')`,
		`insert into issues (key, project_key, number, title, parent_key, priority, status, created_by, rank, created_at)
		 select 'SV-' || lpad(n::text, 2, '0'), 'SV', n, 'Issue ' || n,
		        case when n > 1 and n % 3 <> 0 then 'SV-01' when n % 3 = 0 and n > 3 then 'SV-03' end,
		        case when n = 1 then 1 when n = 3 then 0 end,
		        (array['triage','icebox','backlog','todo','in_progress','testing','needs_review','retro','done'])[n % 9 + 1],
		        '{"kind":"user","id":"alice"}', (array['U','V','a'])[n % 3 + 1],
		        '2026-01-01'::timestamptz + (n / 2) * interval '1 second'
		 from generate_series(1, $1::int) n`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 select key, 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false
		 from issues where project_key = 'SV' and number < $1::int order by key`,
	} {
		args := []any{}
		if strings.Contains(statement, "$1") {
			args = append(args, count)
		}
		if _, err := s.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed the stored sort values' issues: %v", err)
		}
	}
}

// TestTheIssueResolvedValuesFillFillsADatabaseUpgradedFromTheBaseBuild holds writer 4
// (FillIssueResolvedValues) to plan v94's upgrade: a database at the build before the copies, with
// issues, a chain whose priorities they resolve, ties on rank and creation time, every status, and
// rows of issue_last_event, migrates with no copy written (no migration rewrites a row); writes after
// the migration keep their own copies through writers 1 and 5; and the fill, stopped after each
// number of batches in turn and run again, ends each time with every copy equal to its source and
// its row done. Its last batch records done only where nothing is owed: while the fill of
// issue_resolved reads not done, the batch fails and records nothing, and once it reads done the
// fill finishes.
//
// Negative control: a fill with no last batch (CursorFill.last empty) leaves the copies of the row
// a write nulled after its batch passed, and requireCopiesEqualTheirSources names that row.
func TestTheIssueResolvedValuesFillFillsADatabaseUpgradedFromTheBaseBuild(t *testing.T) {
	// Not parallel: it sets the fill's pace (setCursorFillPace), which every run of the fill reads.
	ctx := context.Background()
	s := openMigratedTestStore(t, storedSortValuesBase)
	const count = 14
	seedStoredSortValueIssues(t, ctx, s, count)
	runCursorFillToDone(t, ctx, s, &IssueResolvedFill)
	if err := s.migrate(ctx, migrationFiles); err != nil {
		t.Fatalf("migrate to this build: %v", err)
	}
	var copied int
	if err := s.Pool.QueryRow(ctx, `
		select count(*) from issue_resolved
		where rank is not null or created_at is not null or project_key is not null or status is not null or last_event_id is not null`).Scan(&copied); err != nil {
		t.Fatal(err)
	}
	if copied != 0 {
		t.Fatalf("%d rows of issue_resolved hold a copy after the migrations, want none: no migration writes one", copied)
	}
	if done, err := s.IssueResolvedValuesFillDone(ctx); err != nil || done {
		t.Fatalf("the values fill reads done = %t (%v) on a database with issues at the migration, want not done", done, err)
	}
	// Writes after the migration keep their own copies: writer 1 for a status write with no event,
	// writer 5 for a new event.
	if _, err := s.Pool.Exec(ctx, `update issues set status = 'done' where key = 'SV-02'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('SV-04', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`); err != nil {
		t.Fatal(err)
	}
	var statusCopy *string
	var lastEventCopy *int64
	if err := s.Pool.QueryRow(ctx, `
		select (select status from issue_resolved where issue_key = 'SV-02'),
		       (select last_event_id from issue_resolved where issue_key = 'SV-04')`).Scan(&statusCopy, &lastEventCopy); err != nil {
		t.Fatal(err)
	}
	if statusCopy == nil || *statusCopy != "done" || lastEventCopy == nil {
		t.Fatalf("after the writes, SV-02's status copy = %v and SV-04's last_event_id copy = %v, want done and its new event's id", statusCopy, lastEventCopy)
	}

	const batch = 4
	setCursorFillPace(t, &IssueResolvedValuesFill, batch, 0)
	batches := (count+batch-1)/batch + 1
	for stop := 0; stop <= batches; stop++ {
		t.Run(fmt.Sprintf("stopped after %d batches", stop), func(t *testing.T) {
			if _, err := s.Pool.Exec(ctx, `
				update issue_resolved set rank = null, created_at = null, project_key = null, status = null, last_event_id = null;
				update issue_resolved_values_fill set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8`); err != nil {
				t.Fatalf("set the copies and the fill back to the migration's: %v", err)
			}
			finished := false
			for range stop {
				var err error
				if _, finished, err = IssueResolvedValuesFill.batch(ctx, s, batch); err != nil {
					t.Fatalf("a batch of the fill: %v", err)
				}
				if finished {
					break
				}
			}
			// A write between the stop and the run, behind the cursor: its writer keeps its copy.
			if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`update issues set status = (array['todo','backlog'])[%d %% 2 + 1] where key = 'SV-01'`, stop)); err != nil {
				t.Fatal(err)
			}
			// A copy left null behind the cursor of a fill not yet done is its last batch's to write.
			if !finished {
				if _, err := s.Pool.Exec(ctx, `update issue_resolved set status = null where issue_key = 'SV-01'`); err != nil {
					t.Fatal(err)
				}
			}
			runCursorFillToDone(t, ctx, s, &IssueResolvedValuesFill)
			requireCopiesEqualTheirSources(t, ctx, s, fmt.Sprintf("a fill stopped after %d batches and run again", stop))
		})
	}

	t.Run("the last batch records nothing while the fill of issue_resolved is owed", func(t *testing.T) {
		if _, err := s.Pool.Exec(ctx, `
			update issue_resolved_values_fill set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8;
			update issue_resolved_fill set done = false`); err != nil {
			t.Fatal(err)
		}
		if _, err := IssueResolvedValuesFill.Run(ctx, s); err == nil || !strings.Contains(err.Error(), "still owes") {
			t.Fatalf("the fill with issue_resolved's own fill owed = %v, want the batch to fail on what it still owes", err)
		}
		if done, err := s.IssueResolvedValuesFillDone(ctx); err != nil || done {
			t.Fatalf("the values fill reads done = %t (%v) while issue_resolved's fill is owed, want not done", done, err)
		}
		if _, err := s.Pool.Exec(ctx, `update issue_resolved_fill set done = true`); err != nil {
			t.Fatal(err)
		}
		runCursorFillToDone(t, ctx, s, &IssueResolvedValuesFill)
		requireCopiesEqualTheirSources(t, ctx, s, "the fill run again once issue_resolved's fill is done")
	})
}

// TestTheCopyTriggersWriteNothingOnAnUnchangedUpdate holds writers 1 and 5 to writing a row only
// where a copied value changes: an update of an issue's title alone, `set status = status`, and an
// update of issue_last_event that leaves last_event_id as it is leave the row of issue_resolved
// with its xmin. Its control is a status that does change, which writes the row.
func TestTheCopyTriggersWriteNothingOnAnUnchangedUpdate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	seedStoredSortValueIssues(t, ctx, s, 3)
	requireCopiesEqualTheirSources(t, ctx, s, "the seed")
	xmin := func() string {
		t.Helper()
		var x string
		if err := s.Pool.QueryRow(ctx, `select xmin::text from issue_resolved where issue_key = 'SV-01'`).Scan(&x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	before := xmin()
	for _, statement := range []string{
		`update issues set title = 'Retitled' where key = 'SV-01'`,
		`update issues set status = status where key = 'SV-01'`,
		`update issue_last_event set last_event_id = last_event_id where key = 'SV-01'`,
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		if after := xmin(); after != before {
			t.Errorf("%s moved SV-01's row of issue_resolved from xmin %s to %s, want it unwritten", statement, before, after)
		}
	}
	if _, err := s.Pool.Exec(ctx, `update issues set status = case when status = 'done' then 'todo' else 'done' end where key = 'SV-01'`); err != nil {
		t.Fatal(err)
	}
	if after := xmin(); after == before {
		t.Errorf("a status that changes left SV-01's row of issue_resolved at xmin %s, want it written: the control writes nothing", before)
	}
	requireCopiesEqualTheirSources(t, ctx, s, "the updates")
}

// copyFunctions are the functions migration 20261210120000 adds, and copyTriggers the deferred
// triggers that call them.
var (
	copyFunctions = []string{"issue_resolved_copy_lock", "issues_issue_resolved_values", "issue_last_event_issue_resolved",
		"issue_resolved_values_owed", "issue_resolved_values_fill"}
	copyTriggers = []string{"issues_issue_resolved_values_insert", "issues_issue_resolved_values_update",
		"issue_last_event_issue_resolved_insert", "issue_last_event_issue_resolved_update", "issue_last_event_issue_resolved_delete"}
)

// copyCatalogViolations reads #6769's catalog rule over the copies' functions and triggers: no
// `for share` in a function of copyFunctions, and no deferred trigger of copyTriggers whose
// function, directly or through the functions it calls, updates issues. It reads every function of
// the schema for the calls, as #6769's projectionCatalogViolations does
// (store/priority_members_tree_catalog_test.go at ce22b811), whose test this branch does not hold.
func copyCatalogViolations(t *testing.T, ctx context.Context, s *Store) []string {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `
		select p.proname, p.prosrc from pg_proc p
		join pg_language l on l.oid = p.prolang
		where p.pronamespace = current_schema()::regnamespace
		  and l.lanname in ('plpgsql', 'sql') order by p.proname`)
	if err != nil {
		t.Fatalf("read the function catalog: %v", err)
	}
	source := map[string]string{}
	for rows.Next() {
		var name, body string
		if err := rows.Scan(&name, &body); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		source[name] += body + "\n"
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	share := regexp.MustCompile(`(?i)\bfor\s+share\b(?:\s+nowait\b)?`)
	updatesIssues := regexp.MustCompile(`(?i)\bupdate\s+(?:only\s+)?(?:public\s*\.\s*)?"?issues"?\b`)
	var violations []string
	for _, name := range copyFunctions {
		if _, defined := source[name]; !defined {
			violations = append(violations, name+": not defined")
		}
		for _, lock := range share.FindAllString(source[name], -1) {
			violations = append(violations, name+": "+lock)
		}
	}
	writers := map[string]bool{}
	for name, body := range source {
		writers[name] = updatesIssues.MatchString(body)
	}
	for grew := true; grew; {
		grew = false
		for name, body := range source {
			if writers[name] {
				continue
			}
			for callee, writes := range writers {
				if writes && regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(callee)+`\s*\(`).MatchString(body) {
					writers[name], grew = true, true
					break
				}
			}
		}
	}
	triggerRows, err := s.Pool.Query(ctx, `
		select t.tgname, p.proname, t.tgdeferrable from pg_trigger t
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and t.tgname = any($1::text[]) order by t.tgname`, copyTriggers)
	if err != nil {
		t.Fatalf("read the copy triggers: %v", err)
	}
	defer triggerRows.Close()
	seen := 0
	for triggerRows.Next() {
		var trigger, function string
		var deferrable bool
		if err := triggerRows.Scan(&trigger, &function, &deferrable); err != nil {
			t.Fatal(err)
		}
		seen++
		if !deferrable {
			violations = append(violations, trigger+": not deferrable")
		}
		if writers[function] {
			violations = append(violations, trigger+": "+function+" updates issues")
		}
	}
	if err := triggerRows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != len(copyTriggers) {
		violations = append(violations, fmt.Sprintf("%d of the %d copy triggers exist", seen, len(copyTriggers)))
	}
	slices.Sort(violations)
	return violations
}

// TestTheCopyFunctionsTakeNoShareLockAndUpdateNoIssues holds the copies' functions and deferred
// triggers to #6769's catalog rule (copyCatalogViolations). Its negative control plants a
// `for share` of issues and an `update issues` in issue_resolved_copy_lock, which both writers call,
// and the rule then names the lock and each of the five deferred triggers.
func TestTheCopyFunctionsTakeNoShareLockAndUpdateNoIssues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if violations := copyCatalogViolations(t, ctx, openTestStore(t)); len(violations) != 0 {
		t.Fatalf("the copies' catalog breaks #6769's rule:\n%s", strings.Join(violations, "\n"))
	}
	planted := openTestStore(t)
	if _, err := planted.Pool.Exec(ctx, `
		create or replace function issue_resolved_copy_lock(p_function text, p_key text) returns void language plpgsql as $$
		begin
		  perform 1 from issues where key = p_key for share;
		  update issues set status = status where false;
		end $$`); err != nil {
		t.Fatalf("plant the faults: %v", err)
	}
	want := []string{"issue_resolved_copy_lock: for share"}
	for _, trigger := range copyTriggers {
		function := "issues_issue_resolved_values"
		if strings.HasPrefix(trigger, "issue_last_event_") {
			function = "issue_last_event_issue_resolved"
		}
		want = append(want, trigger+": "+function+" updates issues")
	}
	slices.Sort(want)
	if got := copyCatalogViolations(t, ctx, planted); !slices.Equal(got, want) {
		t.Fatalf("over the planted faults the rule found %v, want exactly %v", got, want)
	}
}

// waitsOnALock answers whether the backend pid waits on a lock.
func waitsOnALock(t *testing.T, ctx context.Context, s *Store, pid uint32) bool {
	t.Helper()
	var waiting bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1 and wait_event_type = 'Lock')`, int32(pid)).Scan(&waiting); err != nil {
		t.Fatalf("read whether backend %d waits on a lock: %v", pid, err)
	}
	return waiting
}

// pidOf is the backend of tx's connection.
func pidOf(tx pgx.Tx) uint32 { return tx.Conn().PgConn().PID() }

// sqlCode is err's SQLSTATE, empty where it is no PostgreSQL error (block_id_key_migrations_test.go's
// sqlState also answers the constraint).
func sqlCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// TestTheBootFillBesideAStatusChangeEndsInNoDeadlock is INFRA-7305's second cycle, in exclusive
// mode, the only mode of this branch: P changes D's status and appends an event to it, so it holds
// D's issues row and its row of issue_last_event, and commits; a batch of writer 4 holds the
// priority_members key exclusive and D's row of issue_resolved, whose status copy differs. P's
// commit waits for the key and holds no row of issue_resolved, and the batch waits on nothing of
// P's, so both commit with no 40P01, and D's copies end equal to their sources.
func TestTheBootFillBesideAStatusChangeEndsInNoDeadlock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	seedStoredSortValueIssues(t, ctx, s, 3)
	if _, err := s.Pool.Exec(ctx, `update issue_resolved set status = null where issue_key = 'SV-02'`); err != nil {
		t.Fatal(err)
	}
	p := beginHolder(t, ctx, s)
	if _, err := p.Exec(ctx, `update issues set status = 'in_progress' where key = 'SV-02'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('SV-02', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`); err != nil {
		t.Fatal(err)
	}
	fill := beginHolder(t, ctx, s)
	for _, statement := range []string{
		`select public.priority_members_lock()`,
		`select cursor from issue_resolved_values_fill for update`,
		`select public.issue_resolved_values_fill(array['SV-02'])`,
	} {
		if _, err := fill.Exec(ctx, statement); err != nil {
			t.Fatalf("the fill's batch: %s: %v", statement, err)
		}
	}
	committed := make(chan error, 1)
	go func() { committed <- p.Commit(ctx) }()
	testwait.Until(t, "P's commit to wait for the key the batch holds", func() (string, bool) {
		if len(committed) == 1 {
			t.Fatalf("P committed while the batch held the key exclusive: %v", <-committed)
		}
		return "waiting", waitsOnALock(t, ctx, s, pidOf(p))
	})
	if err := fill.Commit(ctx); err != nil {
		t.Fatalf("the batch's commit: %v", err)
	}
	if err := testwait.Receive(t, "P's commit once the batch committed", committed); err != nil {
		t.Fatalf("P's commit: %v (SQLSTATE %s), want it committed", err, sqlCode(err))
	}
	requireCopiesEqualTheirSources(t, ctx, s, "the batch and P")
}

// requireTreeMode skips the test on a database whose priority_members_lock has no tree mode:
// #6769's migration 20261209070044 (head ce22b811), which this branch has not merged, makes every
// lock entry point take the key shared in a transaction marked dispatch.dependency_locks = 'tree',
// and the cycles of a marked reparent need it.
func requireTreeMode(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	var tree bool
	if err := s.Pool.QueryRow(ctx, `
		select coalesce(bool_or(prosrc like '%dependency_locks%'), false)
		from pg_proc where proname = 'priority_members_lock'`).Scan(&tree); err != nil {
		t.Fatalf("read priority_members_lock: %v", err)
	}
	if !tree {
		t.Skip("needs #6769's tree mode (migration 20261209070044 at ce22b811, priority_members_lock reading dispatch.dependency_locks), which this branch has not merged; it runs on a merge of #6769's head")
	}
}

// beginMarkedReparent begins R, a transaction marked for tree mode as #6769's markDependencyLocks
// marks a reparent, whose recompute of key's row of issue_resolved then holds that row, as a marked
// reparent's issue_resolved_recompute holds each row of its subtree (its upsert locks a row it
// leaves unchanged too).
func beginMarkedReparent(t *testing.T, ctx context.Context, s *Store, key string) pgx.Tx {
	t.Helper()
	r := beginHolder(t, ctx, s)
	if _, err := r.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks', 'tree', true)`); err != nil {
		t.Fatalf("mark R for tree mode: %v", err)
	}
	if _, err := r.Exec(ctx, `select public.issue_resolved_recompute(array[$1]::text[], false)`, key); err != nil {
		t.Fatalf("R's recompute of %s: %v", key, err)
	}
	return r
}

// copyCycle runs the third case's cycle: R holds D2's row of issue_resolved; P, with no marker,
// runs write (which writes D's copy, then D2's) and commits; once P's commit has ended or waits on
// a lock, R recomputes D. It answers P's commit and R's recompute and commit.
func copyCycle(t *testing.T, ctx context.Context, s *Store, write func(pgx.Tx)) (pErr, rErr error) {
	t.Helper()
	r := beginMarkedReparent(t, ctx, s, "SV-03")
	p := beginHolder(t, ctx, s)
	write(p)
	committed := make(chan error, 1)
	go func() { committed <- p.Commit(ctx) }()
	testwait.Until(t, "P's commit to end or wait on a lock", func() (string, bool) {
		return "neither", len(committed) == 1 || waitsOnALock(t, ctx, s, pidOf(p))
	})
	recomputed := make(chan error, 1)
	go func() {
		_, err := r.Exec(ctx, `select public.issue_resolved_recompute(array['SV-02']::text[], false)`)
		if err == nil {
			err = r.Commit(ctx)
		}
		recomputed <- err
	}()
	pErr = testwait.Receive(t, "P's commit", committed)
	rErr = testwait.Receive(t, "R's recompute of D and its commit", recomputed)
	return pErr, rErr
}

// requireRefusedNotDeadlocked holds the third case's outcome: P refused with 40001 and #6769's
// message, R committed, and no 40P01.
func requireRefusedNotDeadlocked(t *testing.T, pErr, rErr error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(pErr, &pgErr) || pgErr.Code != "40001" || pgErr.Message != IssueResolvedCopyRefusal {
		t.Errorf("P's commit = %v (SQLSTATE %s), want 40001 %q", pErr, sqlCode(pErr), IssueResolvedCopyRefusal)
	}
	if rErr != nil {
		t.Errorf("R = %v (SQLSTATE %s), want it committed", rErr, sqlCode(rErr))
	}
}

// requireDeadlocked holds a negative control's outcome: P or R ended in 40P01.
func requireDeadlocked(t *testing.T, pErr, rErr error) {
	t.Helper()
	if sqlCode(pErr) != "40P01" && sqlCode(rErr) != "40P01" {
		t.Errorf("P = %v and R = %v, want one of them refused with 40P01: the control did not form the cycle", pErr, rErr)
	}
}

// TestACopyWriteAfterTheFirstRefusesBesideAMarkedReparent is the first of plan v94's cycle cases
// (INFRA-7305's architect's third case): P, with no tree marker, writes the copies of D (SV-02)
// and then of D2 (SV-03) in one transaction, its status of each, while a marked reparent's
// recompute R holds D2's row of issue_resolved and then asks for D's. P's copy write of D is its
// first and takes D; its copy write of D2 meets R's row and refuses with 40001 rather than wait;
// R then takes D and commits. No 40P01. Its negative control lets writer 1 wait on every row
// (issue_resolved_copy_lock with no first-write mark): P holds D and waits on D2, R waits on D,
// and the test ends in 40P01. It needs #6769's tree mode (requireTreeMode), in which R holds the key
// shared beside P's commit; in exclusive mode R would hold it exclusive and P would wait for it
// before it touched a row.
func TestACopyWriteAfterTheFirstRefusesBesideAMarkedReparent(t *testing.T) {
	t.Parallel()
	write := func(p pgx.Tx) {
		for _, key := range []string{"SV-02", "SV-03"} {
			if _, err := p.Exec(context.Background(), `update issues set status = 'testing' where key = $1`, key); err != nil {
				t.Fatalf("P's status of %s: %v", key, err)
			}
		}
	}
	t.Run("the copy write of D2 refuses", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openTestStore(t)
		requireTreeMode(t, ctx, s)
		seedStoredSortValueIssues(t, ctx, s, 3)
		pErr, rErr := copyCycle(t, ctx, s, write)
		requireRefusedNotDeadlocked(t, pErr, rErr)
	})
	t.Run("negative control: writer 1 waits on every row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openTestStore(t)
		requireTreeMode(t, ctx, s)
		seedStoredSortValueIssues(t, ctx, s, 3)
		if _, err := s.Pool.Exec(ctx, `
			create or replace function issue_resolved_copy_lock(p_function text, p_key text) returns void language plpgsql as $$
			begin
			  perform 1 from public.issue_resolved where issue_key = p_key for no key update;
			end $$`); err != nil {
			t.Fatalf("let writer 1 wait on every row: %v", err)
		}
		pErr, rErr := copyCycle(t, ctx, s, write)
		requireDeadlocked(t, pErr, rErr)
	})
}

// TestACopyWriteThroughWriterFiveSharesWriterOnesFirstWriteMark is the second cycle case: P holds
// writer 1's row for D (its status of SV-02) and, through writer 5, writes D2's copy (a bare insert
// of an event of SV-03, whose row of issue_last_event the statement trigger raises), while a marked
// reparent's recompute R holds D2's row and then asks for D's. The two writers share one first-write
// mark, so writer 5's write of D2 is P's second and refuses with 40001; R commits; no 40P01. Its
// negative control gives writer 5 a mark of its own (a copy of issue_resolved_copy_lock reading
// another setting): its write of D2 is then its first and waits on R, R waits on D, and the test
// ends in 40P01. It needs #6769's tree mode (requireTreeMode).
func TestACopyWriteThroughWriterFiveSharesWriterOnesFirstWriteMark(t *testing.T) {
	t.Parallel()
	write := func(p pgx.Tx) {
		if _, err := p.Exec(context.Background(), `update issues set status = 'testing' where key = 'SV-02'`); err != nil {
			t.Fatalf("P's status of SV-02: %v", err)
		}
		if _, err := p.Exec(context.Background(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ('SV-03', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`); err != nil {
			t.Fatalf("P's event of SV-03: %v", err)
		}
	}
	t.Run("writer 5's copy write of D2 refuses", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openTestStore(t)
		requireTreeMode(t, ctx, s)
		seedStoredSortValueIssues(t, ctx, s, 3)
		pErr, rErr := copyCycle(t, ctx, s, write)
		requireRefusedNotDeadlocked(t, pErr, rErr)
	})
	t.Run("negative control: writer 5 keeps a mark of its own", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openTestStore(t)
		requireTreeMode(t, ctx, s)
		seedStoredSortValueIssues(t, ctx, s, 3)
		var lock, writer string
		if err := s.Pool.QueryRow(ctx, `
			select pg_get_functiondef('issue_resolved_copy_lock(text, text)'::regprocedure),
			       pg_get_functiondef('issue_last_event_issue_resolved()'::regprocedure)`).Scan(&lock, &writer); err != nil {
			t.Fatalf("read the copy functions: %v", err)
		}
		ownLock := strings.ReplaceAll(strings.Replace(lock, "issue_resolved_copy_lock(", "issue_resolved_copy_lock_own_mark(", 1),
			"dispatch.issue_resolved_copy_waited", "dispatch.issue_resolved_copy_waited_writer5")
		ownWriter := strings.Replace(writer, "public.issue_resolved_copy_lock(", "public.issue_resolved_copy_lock_own_mark(", 1)
		if ownLock == lock || ownWriter == writer {
			t.Fatal("the control found no first-write mark or no call of issue_resolved_copy_lock to give writer 5 its own")
		}
		for _, definition := range []string{ownLock, ownWriter} {
			if _, err := s.Pool.Exec(ctx, definition); err != nil {
				t.Fatalf("give writer 5 a mark of its own: %v", err)
			}
		}
		pErr, rErr := copyCycle(t, ctx, s, write)
		requireDeadlocked(t, pErr, rErr)
	})
}

// TestTheReparentBesideAStatusChangeEndsInNoDeadlock is INFRA-7305's first cycle with the copy
// writers in place: R, a marked reparent, moves G (SV-01) under another root and commits; P has
// changed the status of D (SV-02), a child of G, and appended an event to it, so it holds D's issues
// row and its row of issue_last_event and no row of issue_resolved (writers 1 and 5 run only at its
// commit), and then waits on G's row. At R's commit issue_resolved_recompute rewrites D's row with
// no wait, and #6769's priority_members_recompute asks for D's issues row `for share nowait`, which
// P holds, so R refuses with 40001, or commits where P's row is free by then; P then commits, and
// its copy writes meet no held row. No 40P01. It needs #6769's tree mode (requireTreeMode).
func TestTheReparentBesideAStatusChangeEndsInNoDeadlock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	requireTreeMode(t, ctx, s)
	seedStoredSortValueIssues(t, ctx, s, 3)
	r := beginHolder(t, ctx, s)
	if _, err := r.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks', 'tree', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Exec(ctx, `update issues set parent_key = 'SV-03' where key = 'SV-01'`); err != nil {
		t.Fatalf("R's reparent of G: %v", err)
	}
	p := beginHolder(t, ctx, s)
	if _, err := p.Exec(ctx, `update issues set status = 'testing' where key = 'SV-02'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('SV-02', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() {
		_, err := p.Exec(ctx, `select 1 from issues where key = 'SV-01' for no key update`)
		if err == nil {
			err = p.Commit(ctx)
		}
		waited <- err
	}()
	testwait.Until(t, "P to wait on G's row", func() (string, bool) {
		return "waiting", len(waited) == 1 || waitsOnALock(t, ctx, s, pidOf(p))
	})
	rErr := r.Commit(ctx)
	pErr := testwait.Receive(t, "P's commit once R ended", waited)
	if sqlCode(rErr) == "40P01" || sqlCode(pErr) == "40P01" {
		t.Fatalf("R = %v and P = %v, want no 40P01", rErr, pErr)
	}
	if rErr != nil && sqlCode(rErr) != "40001" {
		t.Errorf("R = %v (SQLSTATE %s), want it committed or refused with 40001", rErr, sqlCode(rErr))
	}
	if pErr != nil {
		t.Errorf("P = %v (SQLSTATE %s), want it committed", pErr, sqlCode(pErr))
	}
	requireCopiesEqualTheirSources(t, ctx, s, "R and P")
}
