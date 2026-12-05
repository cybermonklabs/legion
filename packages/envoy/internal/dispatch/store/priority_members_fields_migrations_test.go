package store

import (
	"context"
	"errors"
	"fmt"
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
// and the recompute that writes them, then the triggers on issues, then the fill's progress row.
// priorityMembersLockOrderVersion is the migration that orders the lock before the session's title
// row and twins the trigger on priority_tuples.
const (
	priorityMembersFieldsVersion     = 20261205102000
	priorityMembersFieldsFillVersion = 20261205102002
	priorityMembersLockOrderVersion  = 20261205204952
)

// migrationLocks is a migration file with the existing tables it locks above ACCESS SHARE and the
// modes it takes there.
type migrationLocks struct {
	file                 string
	wantAboveAccessShare map[string][]string
}

// priorityMembersFieldsMigrationFiles are the three migrations of the stored fields, in the order
// a runner applies them, with the existing tables each locks above ACCESS SHARE and the modes it
// takes there: the columns' migration takes ACCESS EXCLUSIVE on priority_members for its catalog
// write, the trigger's SHARE ROW EXCLUSIVE on issues, and the fill's progress row locks no existing
// table.
var priorityMembersFieldsMigrationFiles = []migrationLocks{
	{"20261205102000_priority_members_fields.up.sql", map[string][]string{"priority_members": {"AccessExclusiveLock"}}},
	{"20261205102001_priority_members_fields_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}},
	{"20261205102002_priority_members_fields_fill.up.sql", map[string][]string{}},
}

// priorityMembersLockedMigrationFiles are the three migrations of the stored fields and, after
// them, the migration of the lock's order, which takes SHARE ROW EXCLUSIVE on priority_tuples.
var priorityMembersLockedMigrationFiles = append(slices.Clip(priorityMembersFieldsMigrationFiles),
	migrationLocks{"20261205204952_priority_members_lock_order.up.sql", map[string][]string{"priority_tuples": {"ShareRowExclusiveLock"}}})

// TestPriorityMembersFieldsMigrationsLockOneTableEach proves that each of the three migrations of
// the fields priority_members stores, and the migration of the lock's order, locks one existing
// table at most above ACCESS SHARE, and waits for no reader of issues or priority_tuples, the
// tables every writer of priority_members writes first: by reading pg_locks while a reader holds
// both, and by pgmigrate's own census under a 1-byte table limit.
//
// For each migration in turn, a second session opens a transaction that reads issues and
// priority_tuples, so it holds ACCESS SHARE on each, as a long read does. The migration then runs
// in a goroutine, in a transaction on a connection of its own. The test reads that session's
// relation locks, granted or not, once the session holds a lock that is not granted or once the
// migration's statements have returned, with its transaction still open. It fails naming each lock
// the session was not granted, and holds the modes above ACCESS SHARE on each existing table to
// the migration's exact set: ACCESS EXCLUSIVE on priority_members for 20261205102000, which adds
// its columns in the catalog alone and so holds it for that write, SHARE ROW EXCLUSIVE on issues
// for 20261205102001, none for 20261205102002, and SHARE ROW EXCLUSIVE on priority_tuples for
// 20261205204952, whose replacement of events_session_title locks no table.
//
// Negative control: an `alter table issues add column zz int;` added to 20261205102000 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits.
//
// Its body copies TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables'. It is folded
// into requireMigrationsTakeNoAccessExclusiveLock, the helper cybermonklabs/legion#7255 (INFRA-5609)
// extracts from that test, when this branch merges main forward after #7255.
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

	for _, spec := range priorityMembersLockedMigrationFiles {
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
		{"priority_tuples"},
	} {
		file := priorityMembersLockedMigrationFiles[at].file
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got := pgmigrate.TouchedTables(string(sqlBytes)); !slices.Equal(got, want) {
			t.Errorf("%s TouchedTables = %v, want %v", file, got, want)
		}
	}

	// The lock's order alone, on a database through the migration before it: the census with a
	// 1-byte table limit exempts it as catalog-only.
	orderDB := openMigratedTestStore(t, migrationBefore(t, priorityMembersLockOrderVersion))
	report, err = census(ctx, orderDB.Pool.Config().ConnString(),
		migrationsThrough(t, priorityMembersLockOrderVersion), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census of %d: %v", priorityMembersLockOrderVersion, err)
	}
	if report.Refused() {
		t.Fatalf("%d refused by 1-byte census: %v\n%s", priorityMembersLockOrderVersion, refusals(report), reportText(report))
	}
	if len(report.Pending) != 1 {
		t.Fatalf("census of %d: want it alone pending:\n%s", priorityMembersLockOrderVersion, reportText(report))
	}
	if got, want := report.Pending[0].TableSizeExemption, "set and create function and create trigger"; got != want {
		t.Errorf("%s TableSizeExemption = %q, want %q", priorityMembersLockedMigrationFiles[3].file, got, want)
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

	statusConn, statusWrite := openWriteTx(t, ctx, db, "status move")
	if _, err := statusWrite.Exec(ctx, `update issues set status = 'in_progress' where key = 'PMFF-1'`); err != nil {
		t.Fatalf("the status move: %v", err)
	}
	issueConn, issueWrite := openWriteTx(t, ctx, db, "issue write")
	if _, err := issueWrite.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, status, created_by, rank)
		values ('PMFF-2', 'PMFF', 2, 'Child', 'PMFF-1', 'needs_review', '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("the issue write's issue: %v", err)
	}
	writers := []int{int(statusConn.PgConn().PID()), int(issueConn.PgConn().PID())}

	migrated := applyMigrationsAsync(t, ctx, db, priorityMembersFieldsVersion, priorityMembersFieldsFillVersion)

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

	requireMigrationsApplied(t, attempts, len(priorityMembersFieldsMigrationFiles), "fields' migrations")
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

// inFlightIndexVersion is 20261205102003_issues_in_flight, the concurrent build of the partial index
// of the open issues in flight that the priorities read over the stored fields reads.
const inFlightIndexVersion = 20261205102003

// aboveShareUpdateExclusive are the table lock modes stronger than SHARE UPDATE EXCLUSIVE, the mode
// a concurrent index build takes on its table: each of them conflicts with the ROW EXCLUSIVE every
// write of the table takes, so a session that holds or asks one holds the table's writers off.
var aboveShareUpdateExclusive = map[string]bool{
	"ShareLock": true, "ShareRowExclusiveLock": true, "ExclusiveLock": true, "AccessExclusiveLock": true,
}

// TestTheInFlightIndexBuildHoldsOffNoWriteOfIssues applies 20261205102003_issues_in_flight as the
// runner applies a marked migration, in one attempt on a connection of its own and outside any
// transaction (applyMigrationOnce, applyNonTransactionalMigration), while a second session holds an
// uncommitted write of issues, as a request's transaction does. A concurrent build waits for every
// transaction that holds a lock on its table when it begins, so the build waits for that one.
//
// Once pg_blocking_pids says a backend of the test's database waits behind the second session, which
// is the build's, the test reads that backend's locks on issues in pg_locks, granted or not. It fails
// on each mode above SHARE UPDATE EXCLUSIVE (aboveShareUpdateExclusive), and unless the backend holds
// SHARE UPDATE EXCLUSIVE on issues, which a concurrent build holds while it waits. Then a third
// session writes another issue, outside any transaction, and the test holds that the write commits
// rather than queue behind the build (lockwaittest.Waiting), and that the build still waits behind
// the second session once it has. Last, it commits the second session's write and holds that the
// build's attempt ends without an error, that the runner recorded the migration, and that the index
// is valid and ready.
//
// A pass shows that the boot that applies this migration in production waits for a request's open
// write of issues and holds off no new one. It does not show how long the build waits.
//
// Negative control: the same statement without `concurrently`. Kept as a marked migration, the set
// does not load: every test that loads it fails with `load migrations: migration
// 20261205102003_issues_in_flight.up.sql: non-transactional migration must be CREATE INDEX
// CONCURRENTLY IF NOT EXISTS`, this one before it builds anything. Without the marker too, the
// runner applies it as an ordinary migration in its transaction, which asks SHARE on issues behind
// the second session's write, and the test fails naming ShareLock (granted false) and the third
// session's write, which waits behind the build.
func TestTheInFlightIndexBuildHoldsOffNoWriteOfIssues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, inFlightIndexVersion))
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PMIF', 'In-flight index build', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
		 values ('PMIF-1', 'PMIF', 1, 'Held by the older write', 'in_progress', '{"kind":"user","id":"alice"}', '00000001'),
		        ('PMIF-2', 'PMIF', 2, 'Written beside the build', 'todo', '{"kind":"user","id":"alice"}', '00000002')`,
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the store: %v", err)
		}
	}

	olderConn, older := openWriteTx(t, ctx, db, "older write")
	if _, err := older.Exec(ctx, `update issues set status = 'testing' where key = 'PMIF-1'`); err != nil {
		t.Fatalf("the older write of PMIF-1: %v", err)
	}
	olderPID := int(olderConn.PgConn().PID())

	built := applyMigrationsAsync(t, ctx, db, inFlightIndexVersion, inFlightIndexVersion)
	buildPID := testwait.Until(t, "the build of the in-flight index to wait behind the older write of issues", func() (int, bool) {
		select {
		case attempts := <-built:
			t.Fatalf("the build of the in-flight index ended before it waited behind the older write of issues, so nothing of its locks beside a write was read: %+v", attempts)
		default:
		}
		var pid int
		if err := db.Pool.QueryRow(ctx, `
			select coalesce((select pid from pg_stat_activity
			                 where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
			                 limit 1), 0)`, olderPID).Scan(&pid); err != nil {
			t.Fatalf("read which backend waits behind the older write: %v", err)
		}
		return pid, pid != 0
	})

	rows, err := db.Pool.Query(ctx, `
		select locktype, mode, granted, relation = 'issues'::regclass
		from pg_locks
		where pid = $1 and (not granted or relation = 'issues'::regclass)
		order by granted desc, locktype, mode`, buildPID)
	if err != nil {
		t.Fatalf("read the build's locks: %v", err)
	}
	type buildLock struct {
		locktype, mode    string
		granted, onIssues bool
	}
	locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (buildLock, error) {
		var l buildLock
		var onIssues *bool
		err := row.Scan(&l.locktype, &l.mode, &l.granted, &onIssues)
		l.onIssues = onIssues != nil && *onIssues
		return l, err
	})
	if err != nil {
		t.Fatalf("read the build's locks: %v", err)
	}
	var read []string
	holdsShareUpdateExclusive := false
	for _, l := range locks {
		read = append(read, fmt.Sprintf("%s %s on issues=%t granted=%t", l.locktype, l.mode, l.onIssues, l.granted))
		if !l.onIssues {
			continue
		}
		if l.mode == "ShareUpdateExclusiveLock" && l.granted {
			holdsShareUpdateExclusive = true
		}
		if aboveShareUpdateExclusive[l.mode] {
			t.Errorf("the build of the in-flight index (backend %d) takes %s on issues (granted %t) while it waits behind the older write, above the SHARE UPDATE EXCLUSIVE a concurrent build takes, which holds off every write of issues",
				buildPID, l.mode, l.granted)
		}
	}
	t.Logf("the build of the in-flight index (backend %d) waits behind the older write (backend %d), with these locks on issues and these waits: %v", buildPID, olderPID, read)
	if !holdsShareUpdateExclusive {
		t.Errorf("the build of the in-flight index (backend %d) holds no SHARE UPDATE EXCLUSIVE on issues while it waits behind the older write, which a concurrent build holds: %v", buildPID, read)
	}

	writer, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the third session: %v", err)
	}
	t.Cleanup(func() { writer.Close(context.Background()) })
	writerPID := int(writer.PgConn().PID())
	wrote := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, `update issues set status = 'in_progress' where key = 'PMIF-2'`)
		wrote <- err
	}()
	committed := testwait.Until(t, "the third session's write of PMIF-2 to commit or to wait on a lock", func() (bool, bool) {
		select {
		case err := <-wrote:
			if err != nil {
				t.Fatalf("the third session's write of PMIF-2: %v", err)
			}
			return true, true
		default:
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)`, writerPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the third session's write waits: %v", err)
		}
		return false, waits
	})
	if committed {
		var stillWaits bool
		if err := db.Pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1))`, buildPID, olderPID).Scan(&stillWaits); err != nil {
			t.Fatalf("read whether the build still waits behind the older write: %v", err)
		}
		if !stillWaits {
			t.Errorf("the build of the in-flight index (backend %d) no longer waits behind the older write once the third session's write committed, so the write did not overlap the build's wait", buildPID)
		} else {
			t.Logf("the third session's write of PMIF-2 (backend %d) committed while the build waited behind the older write", writerPID)
		}
	} else {
		var blockers []int32
		if err := db.Pool.QueryRow(ctx, `select pg_blocking_pids($1)`, writerPID).Scan(&blockers); err != nil {
			t.Fatalf("read what the third session's write waits behind: %v", err)
		}
		t.Errorf("the third session's write of PMIF-2 (backend %d) waits on a lock while the build of the in-flight index waits behind the older write, behind backends %v (the build is %d): the build holds off a write of issues",
			writerPID, blockers, buildPID)
	}

	if err := older.Commit(ctx); err != nil {
		t.Fatalf("commit the older write: %v", err)
	}
	attempts := testwait.Receive(t, "the build of the in-flight index to end", built)
	if !committed {
		if err := testwait.Receive(t, "the third session's write of PMIF-2 to end", wrote); err != nil {
			t.Errorf("the third session's write of PMIF-2, after the older write committed: %v", err)
		}
	}
	requireMigrationsApplied(t, attempts, 1, "in-flight index migration")
	var recorded, valid, ready bool
	if err := db.Pool.QueryRow(ctx, `
		select exists (select from schema_migrations where version = $1),
		       coalesce((select indisvalid from pg_index where indexrelid = to_regclass('issues_in_flight')), false),
		       coalesce((select indisready from pg_index where indexrelid = to_regclass('issues_in_flight')), false)`,
		inFlightIndexVersion).Scan(&recorded, &valid, &ready); err != nil {
		t.Fatalf("read the in-flight index and the record of its migration: %v", err)
	}
	if !recorded || !valid || !ready {
		t.Errorf("after the older write committed, the migration is recorded %t and the index issues_in_flight is valid %t and ready %t, want all three", recorded, valid, ready)
	}
}
