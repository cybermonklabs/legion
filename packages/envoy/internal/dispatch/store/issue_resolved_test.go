package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first and the last of issue_resolved's migrations: the table with its triggers on issues,
// then the triggers on issue_components, then the fill's progress row.
const (
	issueResolvedTableVersion = 20261205103100
	issueResolvedFillVersion  = 20261205103102
)

// issueResolvedMigrationFiles are the three migrations of issue_resolved, in the order a runner
// applies them, with the existing tables each locks above ACCESS SHARE and the modes it takes
// there: each trigger migration takes SHARE ROW EXCLUSIVE on its one table, and the fill's progress
// row locks no existing table.
var issueResolvedMigrationFiles = []struct {
	file                 string
	wantAboveAccessShare map[string][]string
}{
	{"20261205103100_issue_resolved.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}},
	{"20261205103101_issue_resolved_components.up.sql", map[string][]string{"issue_components": {"ShareRowExclusiveLock"}}},
	{"20261205103102_issue_resolved_fill.up.sql", map[string][]string{}},
}

// TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables proves that applying the
// three issue_resolved migrations waits for no reader and takes no ACCESS EXCLUSIVE lock on an
// existing table, and that each takes SHARE ROW EXCLUSIVE on one existing table at most, as
// TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables proves of priority_members':
// by reading pg_locks while a reader holds the tables each migration touches, and by pgmigrate's
// own census under a 1-byte table limit.
//
// For each migration in turn, a second session opens a transaction that reads each existing table
// the migration touches (pgmigrate.TouchedTables), so it holds ACCESS SHARE on each, as a long
// read does. The migration then runs in a transaction on a connection of its own, and the test
// reads that session's relation locks once it holds a lock that is not granted or once its
// statements have returned, with its transaction still open.
//
// Negative controls: an `alter table issues add column zz int;` added to 20261205103100 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits; an INSERT statement added to 20261205103100
// removes its catalog-only exemption and fails the 1-byte census check.
func TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	beforeVersion := migrationBefore(t, issueResolvedTableVersion)

	// Part 1: read the migration session's locks while a reader holds the tables it touches.
	db := openMigratedTestStore(t, beforeVersion)
	rows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')
	`)
	if err != nil {
		t.Fatalf("list tables before issue_resolved migrations: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read existing tables: %v", err)
	}
	existingTables := make(map[string]bool, len(names))
	for _, name := range names {
		existingTables[name] = true
	}

	runner, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect migration runner connection: %v", err)
	}
	t.Cleanup(func() { runner.Close(context.Background()) })
	runnerPID := runner.PgConn().PID()
	reader, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect reader connection: %v", err)
	}
	t.Cleanup(func() { reader.Close(context.Background()) })

	for _, spec := range issueResolvedMigrationFiles {
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + spec.file)
		if err != nil {
			t.Fatalf("read %s: %v", spec.file, err)
		}
		text := string(sqlBytes)

		readerTx, err := reader.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the reader beside %s: %v", spec.file, err)
		}
		var held []string
		for _, table := range pgmigrate.TouchedTables(text) {
			if !existingTables[table] {
				continue
			}
			if _, err := readerTx.Exec(ctx, `select from `+pgx.Identifier{table}.Sanitize()+` limit 0`); err != nil {
				t.Fatalf("read %s beside %s: %v", table, spec.file, err)
			}
			held = append(held, table)
		}
		t.Logf("%s: the reader holds ACCESS SHARE on %v", spec.file, held)

		tx, err := runner.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", spec.file, err)
		}
		applied := make(chan error, 1)
		go func() {
			_, err := tx.Exec(ctx, text)
			applied <- err
		}()
		ended := testwait.Until(t, spec.file+" to end its statements or wait for a lock", func() (bool, bool) {
			if len(applied) == 1 {
				return true, true
			}
			var waiting bool
			if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, runnerPID).Scan(&waiting); err != nil {
				t.Fatalf("read whether %s waits for a lock: %v", spec.file, err)
			}
			return false, waiting
		})

		lockRows, err := db.Pool.Query(ctx, `
			select l.locktype, coalesce(c.relname, ''), l.mode, l.granted
			from pg_locks l
			left join pg_class c on c.oid = l.relation
			where l.pid = $1
			  and (not l.granted
			       or (l.locktype = 'relation'
			           and l.database = (select oid from pg_database where datname = current_database())
			           and c.relnamespace = current_schema()::regnamespace))
			order by 2, 3
		`, runnerPID)
		if err != nil {
			t.Fatalf("read pg_locks during %s: %v", spec.file, err)
		}
		aboveAccessShare := map[string][]string{}
		for lockRows.Next() {
			var locktype, rel, mode string
			var granted bool
			if err := lockRows.Scan(&locktype, &rel, &mode, &granted); err != nil {
				lockRows.Close()
				t.Fatalf("scan lock row during %s: %v", spec.file, err)
			}
			if !granted {
				t.Errorf("%s waits for %s on %s %s, which it was not granted while the reader held ACCESS SHARE on %v", spec.file, mode, locktype, rel, held)
			}
			if locktype != "relation" || !existingTables[rel] {
				continue
			}
			t.Logf("%s lock on existing table %s: %s (granted %t)", spec.file, rel, mode, granted)
			if mode == "AccessExclusiveLock" {
				t.Errorf("%s takes AccessExclusiveLock on %s, an existing table that long reads hold", spec.file, rel)
			}
			if mode != "AccessShareLock" {
				aboveAccessShare[rel] = append(aboveAccessShare[rel], mode)
			}
		}
		if err := lockRows.Err(); err != nil {
			t.Fatalf("iterate lock rows during %s: %v", spec.file, err)
		}
		for rel, modes := range aboveAccessShare {
			if want := spec.wantAboveAccessShare[rel]; !slices.Equal(modes, want) {
				t.Errorf("%s locked existing table %s with %v, want %v", spec.file, rel, modes, want)
			}
		}
		for rel, want := range spec.wantAboveAccessShare {
			if got, locked := aboveAccessShare[rel]; !locked {
				t.Errorf("%s locked existing table %s with %v, want %v", spec.file, rel, got, want)
			}
		}

		// The reader ends before the migration is waited for, so a migration that waits for it
		// goes on and its statements return.
		if err := readerTx.Rollback(ctx); err != nil {
			t.Fatalf("end the reader beside %s: %v", spec.file, err)
		}
		var applyErr error
		if ended {
			applyErr = <-applied
		} else {
			applyErr = testwait.Receive(t, spec.file+"'s statements to return once the reader ended", applied)
		}
		if applyErr != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %s beside the reader: %v", spec.file, applyErr)
		}
		if t.Failed() {
			_ = tx.Rollback(ctx)
			t.FailNow()
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", spec.file, err)
		}
	}

	// Part 2: pgmigrate's pre-deploy census with a 1-byte table limit exempts both trigger
	// migrations as catalog-only and passes the fill's progress row with zero refusals.
	censusDB := openMigratedTestStore(t, beforeVersion)
	report, err := census(ctx, censusDB.Pool.Config().ConnString(),
		migrationsThrough(t, issueResolvedFillVersion), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Fatalf("issue_resolved migrations refused by 1-byte census: %v\n%s", refusals(report), reportText(report))
	}
	if len(report.Pending) != len(issueResolvedMigrationFiles) {
		t.Fatalf("pending = %d, want %d (%v)", len(report.Pending), len(issueResolvedMigrationFiles), report.Pending)
	}
	for at, want := range []string{
		"set and create table and create function and create trigger",
		"set and create function and create trigger",
	} {
		if got := report.Pending[at].TableSizeExemption; got != want {
			t.Errorf("%s TableSizeExemption = %q, want %q", issueResolvedMigrationFiles[at].file, got, want)
		}
	}
	for _, tbl := range report.Pending[2].Tables {
		if tbl.Exists {
			t.Errorf("%s touched existing table %s, want only new table issue_resolved_fill", issueResolvedMigrationFiles[2].file, tbl.Name)
		}
	}

	// Part 3: the tables each migration's statements lock above ACCESS SHARE, as the census reads
	// them: each trigger migration names one source table.
	for at, want := range [][]string{
		{"issues"},
		{"issue_components"},
		{"issue_resolved_fill"},
	} {
		file := issueResolvedMigrationFiles[at].file
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got := pgmigrate.TouchedTables(string(sqlBytes)); !slices.Equal(got, want) {
			t.Errorf("%s TouchedTables = %v, want %v", file, got, want)
		}
	}
}

// TestIssueResolvedRecomputeRefusesAFixedSnapshot holds issue_resolved_recompute, the table's one
// writer, to refusing REPEATABLE READ and SERIALIZABLE, under which its reads would not see a write
// committed while it waited for the lock, and to running under READ COMMITTED.
func TestIssueResolvedRecomputeRefusesAFixedSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, issueResolvedFillVersion)
	for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable, pgx.ReadCommitted} {
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation})
		if err != nil {
			t.Fatalf("begin %s: %v", isolation, err)
		}
		_, err = tx.Exec(ctx, `select public.issue_resolved_recompute(array['NONE-1'], true)`)
		_ = tx.Rollback(ctx)
		var pgErr *pgconn.PgError
		refused := errors.As(err, &pgErr) && pgErr.Code == "55000"
		if want := isolation != pgx.ReadCommitted; refused != want {
			t.Errorf("issue_resolved_recompute under %s: refused %t (%v), want refused %t", isolation, refused, err, want)
		}
	}
}

func setIssueResolvedFillBatchSize(t *testing.T, size int) {
	t.Helper()
	prev := issueResolvedBatchSize
	t.Cleanup(func() { issueResolvedBatchSize = prev })
	issueResolvedBatchSize = size
}

func setIssueResolvedFillProgressEvery(t *testing.T, every time.Duration) {
	t.Helper()
	prev := issueResolvedProgressEvery
	t.Cleanup(func() { issueResolvedProgressEvery = prev })
	issueResolvedProgressEvery = every
}

// TestTheIssueResolvedFillLogsItsStartItsProgressAndItsFinish verifies that FillIssueResolved
// writes the row of every issue the table lacks, logs its start, intermediate progress lines, and
// its finish with issue and batch counts and duration, and logs its single nothing-to-do line when
// called again after done is true.
func TestTheIssueResolvedFillLogsItsStartItsProgressAndItsFinish(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) and the package's batch size
	// and progress period, which every fill of this package reads.
	ctx := context.Background()
	database := migratedEmptyStore(t)

	const issueCount = 12
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('IRFL', 'Resolved Fill', 'alice@d.example')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, priority, created_by, rank)
		select 'IRFL-' || lpad(n::text, 2, '0'), 'IRFL', n, 'Issue ' || n,
		       case when n > 1 then 'IRFL-01' end, case when n = 1 then 2 end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n
		order by n
	`, issueCount); err != nil {
		t.Fatalf("seed issues: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from issue_resolved`); err != nil {
		t.Fatalf("clear issue_resolved: %v", err)
	}

	setIssueResolvedFillBatchSize(t, 4)
	setIssueResolvedFillProgressEvery(t, 0)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	if done, err := database.IssueResolvedFillDone(ctx); err != nil || done {
		t.Fatalf("issue_resolved_fill.done = %t (%v) before the fill ran, want false", done, err)
	}
	processed, err := database.FillIssueResolved(ctx)
	if err != nil {
		t.Fatalf("fill issue_resolved: %v", err)
	}
	if processed != issueCount {
		t.Errorf("FillIssueResolved processed %d issues, want %d", processed, issueCount)
	}
	if done, err := database.IssueResolvedFillDone(ctx); err != nil || !done {
		t.Errorf("issue_resolved_fill.done = %t (%v) after the fill finished, want true", done, err)
	}
	var inherited int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from issue_resolved
		where issue_key like 'IRFL-%' and priority = 2
		  and priority_source is not distinct from case when issue_key = 'IRFL-01' then null else 'IRFL-01' end`).Scan(&inherited); err != nil {
		t.Fatalf("count the filled rows: %v", err)
	}
	if inherited != issueCount {
		t.Errorf("the fill wrote %d rows that resolve IRFL-01's priority, want %d", inherited, issueCount)
	}

	began := oneLine(t, records, issueResolvedFillBeganLine)
	if from := loggedAttr(t, began, "from_key").String(); from != "" {
		t.Errorf("from_key = %q, want empty cursor", from)
	}
	if batch := loggedAttr(t, began, "batch").Int64(); batch != 4 {
		t.Errorf("batch = %d, want 4", batch)
	}
	filling := loggedLines(records, issueResolvedFillFillingLine)
	if len(filling) == 0 {
		t.Fatal("expected at least one intermediate progress line")
	}
	var climbed int64
	for _, line := range filling {
		issues := loggedAttr(t, line, "issues").Int64()
		if issues <= climbed {
			t.Errorf("progress issues = %d after %d; want strictly increasing", issues, climbed)
		}
		climbed = issues
	}
	finished := oneLine(t, records, issueResolvedFillFinishedLine)
	if issues := loggedAttr(t, finished, "issues").Int64(); issues != issueCount {
		t.Errorf("finish issues = %d, want %d", issues, issueCount)
	}
	if batches := loggedAttr(t, finished, "batches").Int64(); batches < 3 {
		t.Errorf("finish batches = %d, want >= 3", batches)
	}
	if duration := loggedAttr(t, finished, "duration").Duration(); duration <= 0 {
		t.Errorf("finish duration = %v, want > 0", duration)
	}

	// A second call reads done = true and logs nothing-to-do once.
	after := &logtest.Recorder{}
	restore := logtest.Swap(t, after)
	defer restore()
	again, err := database.FillIssueResolved(ctx)
	if err != nil {
		t.Fatalf("run the finished fill again: %v", err)
	}
	if again != 0 {
		t.Errorf("a second FillIssueResolved processed %d issues, want 0", again)
	}
	oneLine(t, after, issueResolvedFillNothingLine)
}

// TestIssueResolvedFillWaitsForTransactionsOlderThanTheMigration proves that FillIssueResolved
// holds off until every transaction whose xid is at or below issue_resolved_fill.migration_xid has
// ended, keeping issue_resolved_fill.done false throughout that wait, and that once it has, the
// row of an issue that transaction wrote resolves what its chain holds.
func TestIssueResolvedFillWaitsForTransactionsOlderThanTheMigration(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), whose waiting line it reads.
	ctx := context.Background()
	database := openMigratedTestStore(t, migrationBefore(t, issueResolvedTableVersion))
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('IRXW', 'Xid Wait', 'alice@d.example')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, priority, created_by, rank)
		values ('IRXW-1', 'IRXW', 1, 'Root', 0, '{"kind":"user","id":"alice"}', '00000001')
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}

	// A transaction opened before the issue_resolved migrations run, with an xid strictly older
	// than 20261205103102's migration_xid, which writes a child under the root once they have.
	oldConn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the pre-migration writer: %v", err)
	}
	defer oldConn.Close(ctx)
	oldTx, err := oldConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pre-migration transaction: %v", err)
	}
	defer oldTx.Rollback(ctx)
	if _, err := oldTx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("assign an xid to the pre-migration transaction: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate with the pre-migration transaction open: %v", err)
	}

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fillDone := make(chan error, 1)
	go func() {
		_, err := database.FillIssueResolved(ctx)
		fillDone <- err
	}()
	testwait.Eventually(t, "FillIssueResolved to wait for the pre-migration xid", func() bool {
		return len(loggedLines(records, issueResolvedFillWaitingLine)) > 0
	})
	if done, err := database.IssueResolvedFillDone(ctx); err != nil || done {
		t.Fatalf("issue_resolved_fill.done = %t (%v) while a pre-migration transaction was still open, want false", done, err)
	}
	select {
	case err := <-fillDone:
		t.Fatalf("FillIssueResolved returned early (%v) while a pre-migration transaction was still open", err)
	default:
	}

	if _, err := oldTx.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('IRXW-2', 'IRXW', 2, 'Child', 'IRXW-1', '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("write the child in the pre-migration transaction: %v", err)
	}
	if err := oldTx.Commit(ctx); err != nil {
		t.Fatalf("commit the pre-migration transaction: %v", err)
	}
	if err := testwait.Receive(t, "FillIssueResolved to finish after the pre-migration transaction committed", fillDone); err != nil {
		t.Fatalf("FillIssueResolved failed: %v", err)
	}
	var priority *int16
	var source *string
	if err := database.Pool.QueryRow(ctx, `select priority, priority_source from issue_resolved where issue_key = 'IRXW-2'`).Scan(&priority, &source); err != nil {
		t.Fatalf("read the child's row after the fill: %v", err)
	}
	if priority == nil || *priority != 0 || source == nil || *source != "IRXW-1" {
		t.Errorf("after the fill the child's row resolves priority %v from %v, want 0 from IRXW-1", priority, source)
	}
	if done, err := database.IssueResolvedFillDone(ctx); err != nil || !done {
		t.Errorf("issue_resolved_fill.done = %t (%v) after the fill completed, want true", done, err)
	}
}
