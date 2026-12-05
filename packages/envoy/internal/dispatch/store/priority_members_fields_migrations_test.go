package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The first and the last of the migrations of the fields priority_members stores: the columns
// and the recompute that writes them, then the trigger on issues, then the fill's progress row.
const (
	priorityMembersFieldsVersion     = 20261205102000
	priorityMembersFieldsFillVersion = 20261205102002
)

// priorityMembersFieldsMigrationFiles are the three migrations of the stored fields, in the order
// a runner applies them, with the existing tables each locks above ACCESS SHARE and the modes it
// takes there: the columns' migration takes ACCESS EXCLUSIVE on priority_members for its catalog
// write, the trigger's SHARE ROW EXCLUSIVE on issues, and the fill's progress row locks no existing
// table.
var priorityMembersFieldsMigrationFiles = []struct {
	file                 string
	wantAboveAccessShare map[string][]string
}{
	{"20261205102000_priority_members_fields.up.sql", map[string][]string{"priority_members": {"AccessExclusiveLock"}}},
	{"20261205102001_priority_members_fields_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}},
	{"20261205102002_priority_members_fields_fill.up.sql", map[string][]string{}},
}

// TestPriorityMembersFieldsMigrationsLockOneTableEach proves that each of the three migrations of
// the fields priority_members stores locks one existing table at most above ACCESS SHARE, and waits
// for no reader of issues or priority_tuples, the tables every writer of priority_members writes
// first: by reading pg_locks while a reader holds both, and by pgmigrate's own census under a
// 1-byte table limit.
//
// For each migration in turn, a second session opens a transaction that reads issues and
// priority_tuples, so it holds ACCESS SHARE on each, as a long read does. The migration then runs
// in a goroutine, in a transaction on a connection of its own. The test reads that session's
// relation locks, granted or not, once the session holds a lock that is not granted or once the
// migration's statements have returned, with its transaction still open. It fails naming each lock
// the session was not granted, and holds the modes above ACCESS SHARE on each existing table to
// the migration's exact set: ACCESS EXCLUSIVE on priority_members for 20261205102000, which adds
// its columns in the catalog alone and so holds it for that write, SHARE ROW EXCLUSIVE on issues
// for 20261205102001, and none for 20261205102002.
//
// Negative control: an `alter table issues add column zz int;` added to 20261205102000 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits.
func TestPriorityMembersFieldsMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	beforeVersion := migrationBefore(t, priorityMembersFieldsVersion)

	db := openMigratedTestStore(t, beforeVersion)
	rows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')
	`)
	if err != nil {
		t.Fatalf("list tables before the fields' migrations: %v", err)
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

	for _, spec := range priorityMembersFieldsMigrationFiles {
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + spec.file)
		if err != nil {
			t.Fatalf("read %s: %v", spec.file, err)
		}
		readerTx, err := reader.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the reader beside %s: %v", spec.file, err)
		}
		held := []string{"issues", "priority_tuples"}
		for _, table := range held {
			if _, err := readerTx.Exec(ctx, `select from `+pgx.Identifier{table}.Sanitize()+` limit 0`); err != nil {
				t.Fatalf("read %s beside %s: %v", table, spec.file, err)
			}
		}

		tx, err := runner.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", spec.file, err)
		}
		applied := make(chan error, 1)
		go func() {
			_, err := tx.Exec(ctx, string(sqlBytes))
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

	// The census with a 1-byte table limit exempts the two first migrations as catalog-only and
	// passes the fill's progress row with zero refusals.
	censusDB := openMigratedTestStore(t, beforeVersion)
	report, err := census(ctx, censusDB.Pool.Config().ConnString(),
		migrationsThrough(t, priorityMembersFieldsFillVersion), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Fatalf("the fields' migrations refused by 1-byte census: %v\n%s", refusals(report), reportText(report))
	}
	if len(report.Pending) != len(priorityMembersFieldsMigrationFiles) {
		t.Fatalf("pending = %d, want %d (%v)", len(report.Pending), len(priorityMembersFieldsMigrationFiles), report.Pending)
	}
	for at, want := range []string{
		"set and alter table and create function",
		"set and create trigger",
	} {
		if got := report.Pending[at].TableSizeExemption; got != want {
			t.Errorf("%s TableSizeExemption = %q, want %q", priorityMembersFieldsMigrationFiles[at].file, got, want)
		}
	}
	for _, tbl := range report.Pending[2].Tables {
		if tbl.Exists {
			t.Errorf("%s touched existing table %s, want only new table priority_members_fields_fill", priorityMembersFieldsMigrationFiles[2].file, tbl.Name)
		}
	}
	for at, want := range [][]string{
		{"priority_members"},
		{"issues"},
		{"priority_members_fields_fill"},
	} {
		file := priorityMembersFieldsMigrationFiles[at].file
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got := pgmigrate.TouchedTables(string(sqlBytes)); !slices.Equal(got, want) {
			t.Errorf("%s TouchedTables = %v, want %v", file, got, want)
		}
	}
}

// TestThePriorityMembersFieldsMigrationsApplyBesideIssueWrites applies the three migrations of the
// fields priority_members stores, each in one attempt as the runner applies it
// (applyMigrationOnce), while two writes of issues are open: an issue write that inserts an issue
// under a member issue, whose deferred recompute writes priority_members at its commit, and a
// status move of that member issue. The columns' migration takes priority_members, which neither
// write holds before its commit, so it does not wait for them; the trigger's migration waits for
// both behind their hold of issues, and each commits beside it, its recompute writing
// priority_members, which no migration then holds. The test fails where any migration's attempt
// gives up on its lock wait (55P03) or deadlocks (40P01), where a write deadlocks, and where either
// write's commit waits past priorityWriteWaitBound. The fill of the fields then runs, once both
// writes, which began before its migration, have ended, and each row holds its issue's status: the
// status move's too, which fired no trigger since it was written before 20261205102001.
//
// It stays serial: it holds a wall-clock bound, the span from a write's commit to its return, which
// other tests' load on the same server could stretch.
//
// Negative control: the trigger created in 20261205102000 beside the columns, in place of
// 20261205102001: its attempt holds priority_members ACCESS EXCLUSIVE while it waits for issues
// behind the two writes, and the issue write's commit waits for priority_members behind it, until
// the attempt gives up after 500 ms with 55P03.
func TestThePriorityMembersFieldsMigrationsApplyBesideIssueWrites(t *testing.T) {
	// Not parallel: it holds priorityWriteWaitBound, the span from a write's commit to its return,
	// which the parallel tests' load on the same server could stretch.
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, priorityMembersFieldsVersion))
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PMFF', 'Fields lock order', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('PMFF-1', 'PMFF', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		 values ('issue', 'PMFF-1', 'advances', 'priority', 'fields-a', now(), '{"kind":"user","id":"alice"}', 0, true)`,
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the store: %v", err)
		}
	}

	open := func(name string) (*pgx.Conn, pgx.Tx) {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect the %s: %v", name, err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the %s: %v", name, err)
		}
		return conn, tx
	}
	statusConn, statusWrite := open("status move")
	if _, err := statusWrite.Exec(ctx, `update issues set status = 'in_progress' where key = 'PMFF-1'`); err != nil {
		t.Fatalf("the status move: %v", err)
	}
	issueConn, issueWrite := open("issue write")
	if _, err := issueWrite.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, status, created_by, rank)
		values ('PMFF-2', 'PMFF', 2, 'Child', 'PMFF-1', 'needs_review', '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("the issue write's issue: %v", err)
	}
	writers := []int{int(statusConn.PgConn().PID()), int(issueConn.PgConn().PID())}

	migrations := shippedMigrations(t)
	type attempt struct {
		name string
		err  error
	}
	migrated := make(chan []attempt, 1)
	go func() {
		var attempts []attempt
		for _, migration := range migrations {
			if migration.Version < priorityMembersFieldsVersion || migration.Version > priorityMembersFieldsFillVersion {
				continue
			}
			err := db.applyMigrationOnce(ctx, migrations, migration)
			attempts = append(attempts, attempt{migration.Name, err})
			if err != nil {
				break
			}
		}
		migrated <- attempts
	}()

	behindWrites := testwait.Until(t, "a migration to wait behind the writes of issues", func() (bool, bool) {
		if len(migrated) == 1 {
			return false, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where `+lockwaittest.Waiting+` and pg_blocking_pids(pid) && $1::int[])
		`, writers).Scan(&waits); err != nil {
			t.Fatalf("read whether a migration waits behind the writes: %v", err)
		}
		return true, waits
	})
	if !behindWrites {
		t.Fatalf("the migrations ended before any waited behind the writes of issues, so the writes no longer overlap them: %+v", <-migrated)
	}

	type step struct {
		name string
		took time.Duration
		err  error
	}
	var steps []step
	for _, write := range []struct {
		name string
		tx   pgx.Tx
	}{{"the status move's commit", statusWrite}, {"the issue write's commit", issueWrite}} {
		start := time.Now()
		err := write.tx.Commit(ctx)
		steps = append(steps, step{write.name, time.Since(start), err})
	}
	attempts := testwait.Receive(t, "the fields' migrations to end", migrated)

	applied := 0
	for _, a := range attempts {
		var pgErr *pgconn.PgError
		switch {
		case a.err == nil:
			applied++
			t.Logf("%s applied beside both writes", a.name)
		case errors.As(a.err, &pgErr) && pgErr.Code == "55P03":
			t.Errorf("%s gave up on its lock wait (55P03) beside the two writes: %v", a.name, a.err)
		case errors.As(a.err, &pgErr) && pgErr.Code == "40P01":
			t.Errorf("%s deadlocked (40P01) with the two writes: %v", a.name, a.err)
		default:
			t.Errorf("apply %s beside the two writes: %v", a.name, a.err)
		}
	}
	if applied != len(priorityMembersFieldsMigrationFiles) {
		t.Errorf("%d of the %d fields' migrations applied", applied, len(priorityMembersFieldsMigrationFiles))
	}
	for _, s := range steps {
		var pgErr *pgconn.PgError
		switch {
		case errors.As(s.err, &pgErr) && pgErr.Code == "40P01":
			t.Errorf("%s deadlocked (40P01) with the migrations: %v", s.name, s.err)
		case s.err != nil:
			t.Errorf("%s: %v", s.name, s.err)
		}
		t.Logf("%s took %s beside the migrations", s.name, s.took)
		if s.took > priorityWriteWaitBound {
			t.Errorf("%s took %s beside the migrations, want at most %s (priorityWriteWaitBound)", s.name, s.took, priorityWriteWaitBound)
		}
	}
	if _, err := db.FillPriorityMembersFields(ctx); err != nil {
		t.Fatalf("fill the fields after the migrations: %v", err)
	}
	for _, want := range []struct{ key, status string }{{"PMFF-1", "in_progress"}, {"PMFF-2", "needs_review"}} {
		var status *string
		if err := db.Pool.QueryRow(ctx, `select status from priority_members where issue_key = $1`, want.key).Scan(&status); err != nil {
			t.Fatalf("read the row of %s: %v", want.key, err)
		}
		if status == nil || *status != want.status {
			t.Errorf("after the fill, the row of %s stores status %v, want %s", want.key, status, want.status)
		}
	}
}
