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

// The first and the last of the stored priority membership's migrations: the table with its
// trigger on issues, then the trigger on priority_tuples, then the fill's progress row.
const (
	priorityMembersTableVersion = 20261203101732
	priorityMembersFillVersion  = 20261203101734
)

// priorityMembersMigrationFiles are the three migrations of the stored priority membership, in the
// order a runner applies them, with the existing tables each locks above ACCESS SHARE and the modes
// it takes there: each trigger migration takes SHARE ROW EXCLUSIVE on its one table, and the fill's
// progress row locks no existing table.
var priorityMembersMigrationFiles = []struct {
	file                 string
	wantAboveAccessShare map[string][]string
}{
	{"20261203101732_priority_members.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}},
	{"20261203101733_priority_members_tuples.up.sql", map[string][]string{"priority_tuples": {"ShareRowExclusiveLock"}}},
	{"20261203101734_priority_members_fill.up.sql", map[string][]string{}},
}

// TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables proves that applying the three
// priority_members migrations waits for no reader and takes no ACCESS EXCLUSIVE lock on an existing
// table, and that each takes SHARE ROW EXCLUSIVE on one existing table at most: by reading
// pg_locks while a reader holds the tables each migration touches, and by pgmigrate's own census
// under a 1-byte table limit.
//
// For each migration in turn, a second session opens a transaction that reads each existing table
// the migration touches (pgmigrate.TouchedTables), so it holds ACCESS SHARE on each, as a long
// read does. The migration then runs in a goroutine, in a transaction on a connection of its own.
// The test reads that session's relation locks, granted or not, once the session holds a lock that
// is not granted or once the migration's statements have returned, with its transaction still
// open. It fails naming each lock the session was not granted, with its table and mode, and each
// ACCESS EXCLUSIVE lock on an existing table, and it holds the modes above ACCESS SHARE on each
// existing table to the migration's exact set.
//
// Negative controls: an `alter table issues add column zz int;` added to 20261203101732 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits; an INSERT statement added to 20261203101732
// removes its catalog-only exemption and fails the 1-byte census check.
func TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	beforeVersion := migrationBefore(t, priorityMembersTableVersion)

	// Part 1: read the migration session's locks while a reader holds the tables it touches.
	db := openMigratedTestStore(t, beforeVersion)
	rows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')
	`)
	if err != nil {
		t.Fatalf("list tables before priority_members migrations: %v", err)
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

	for _, spec := range priorityMembersMigrationFiles {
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
		// The loop above reports each table the migration locked with modes its spec does not
		// want; this one, each table the spec wants locked that it did not lock above ACCESS SHARE.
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

	// Part 2: pgmigrate pre-deploy census with a 1-byte table limit exempts both trigger migrations
	// as catalog-only and passes the fill's progress row with zero refusals.
	censusDB := openMigratedTestStore(t, beforeVersion)
	report, err := census(ctx, censusDB.Pool.Config().ConnString(),
		migrationsThrough(t, priorityMembersFillVersion), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Fatalf("priority_members migrations refused by 1-byte census: %v\n%s", refusals(report), reportText(report))
	}
	if len(report.Pending) != len(priorityMembersMigrationFiles) {
		t.Fatalf("pending = %d, want %d (%v)", len(report.Pending), len(priorityMembersMigrationFiles), report.Pending)
	}
	for at, want := range []string{
		"set and create table and create index and create function and create trigger",
		"set and create function and create trigger",
	} {
		if got := report.Pending[at].TableSizeExemption; got != want {
			t.Errorf("%s TableSizeExemption = %q, want %q", priorityMembersMigrationFiles[at].file, got, want)
		}
	}
	for _, tbl := range report.Pending[2].Tables {
		if tbl.Exists {
			t.Errorf("%s touched existing table %s, want only new table priority_members_fill", priorityMembersMigrationFiles[2].file, tbl.Name)
		}
	}

	// Part 3: the tables each migration's statements lock above ACCESS SHARE, as the census reads
	// them: each trigger migration names one source table.
	for at, want := range [][]string{
		{"issues", "priority_members"},
		{"priority_tuples"},
		{"priority_members_fill"},
	} {
		file := priorityMembersMigrationFiles[at].file
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got := pgmigrate.TouchedTables(string(sqlBytes)); !slices.Equal(got, want) {
			t.Errorf("%s TouchedTables = %v, want %v", file, got, want)
		}
	}
}

// priorityWriteWaitBound is how long a priority write may wait on the priority_members migrations
// in TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders. It is below the 500 ms
// lock_timeout each trigger migration sets, so a write that a migration holds until the
// migration's lock wait gives up fails it as well as the attempt's 55P03, and far above the few
// milliseconds a migration needs, once the write it waited for has committed, to create its
// trigger and commit.
const priorityWriteWaitBound = 400 * time.Millisecond

// TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders applies the three
// priority_members migrations, each in one attempt as the runner applies it (applyMigrationOnce),
// while two writes that lock issues and priority_tuples in opposite orders are open:
//
//   - a priority write, which appends tuples to priority_tuples (a priority's attribute and state
//     tuples; the test stands an `advances` tuple in for them, which takes the same ROW EXCLUSIVE
//     lock) and then its event, whose append runs `update issues … where issues.key = $1`
//     (events/broker.go), which takes ROW EXCLUSIVE on issues although an event that no issue owns
//     matches no row;
//   - an issue write, which inserts an issue with a parent (api/issue_create.go) and then its
//     `advances` tuple, which only an issue write appends.
//
// The priority write has appended its tuple and the issue write has inserted its issue when the
// migrations start. Once a migration waits behind the issue write, the priority write goes on to
// its event's update, and once that update waits too, the issue write appends its tuple and
// commits. A migration that held the lock of one of the two tables while it waited for the other
// would then wait for the priority write while the priority write waits for it, until its
// lock_timeout ended its attempt. The test fails where any migration's attempt gives up on its
// lock wait (55P03) or deadlocks (40P01), where a write deadlocks, and where either write's step
// after the migrations started waits past priorityWriteWaitBound.
//
// It stays serial: it holds a wall-clock bound, the span from a write's statement to its commit,
// which other tests' load on the same server could stretch.
//
// Negative control: a single migration that creates both triggers, the one on issues and the one on
// priority_tuples, in place of 20261203101732 and 20261203101733: its attempt takes SHARE ROW
// EXCLUSIVE on issues and then waits for priority_tuples behind the priority write, which waits
// for issues behind it, and the attempt gives up after 500 ms with 55P03.
func TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, priorityMembersTableVersion))
	const project = "PMLO"
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'Lock order', 'alice@d.example')`, project); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PMLO-1', 'PMLO', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')
	`); err != nil {
		t.Fatalf("write the parent issue: %v", err)
	}

	const appendAdvances = `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', $1, 'advances', 'priority', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`

	priorityConn, priorityWrite := openWriteTx(t, ctx, db, "priority write")
	if _, err := priorityWrite.Exec(ctx, appendAdvances, "PMLO-1", "lock-order-a"); err != nil {
		t.Fatalf("the priority write's tuple: %v", err)
	}
	issueConn, issueWrite := openWriteTx(t, ctx, db, "issue write")
	if _, err := issueWrite.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('PMLO-2', 'PMLO', 2, 'Child', 'PMLO-1', '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("the issue write's issue: %v", err)
	}
	priorityPID, issuePID := priorityConn.PgConn().PID(), issueConn.PgConn().PID()

	migrated := applyMigrationsAsync(t, ctx, db, priorityMembersTableVersion, priorityMembersFillVersion)

	behindIssueWrite := testwait.Until(t, "a migration to wait behind the issue write", func() (bool, bool) {
		if len(migrated) == 1 {
			return false, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, issuePID).Scan(&waits); err != nil {
			t.Fatalf("read whether a migration waits behind the issue write: %v", err)
		}
		return true, waits
	})
	if !behindIssueWrite {
		t.Fatalf("the migrations ended before any waited behind the issue write, so the writes no longer overlap them: %+v", <-migrated)
	}

	type step struct {
		took time.Duration
		err  error
	}
	priorityEvent := make(chan step, 1)
	go func() {
		start := time.Now()
		_, err := priorityWrite.Exec(ctx, `update issues set last_seq = last_seq + 1 where issues.key = $1`, "lock-order-a")
		if err == nil {
			err = priorityWrite.Commit(ctx)
		}
		priorityEvent <- step{time.Since(start), err}
	}()
	testwait.Until(t, "the priority write's event to wait or end", func() (bool, bool) {
		if len(priorityEvent) == 1 {
			return true, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, priorityPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the priority write waits: %v", err)
		}
		return waits, waits
	})

	start := time.Now()
	_, err := issueWrite.Exec(ctx, appendAdvances, "PMLO-2", "lock-order-b")
	if err == nil {
		err = issueWrite.Commit(ctx)
	}
	issueTuple := step{time.Since(start), err}

	attempts := testwait.Receive(t, "the priority_members migrations to end", migrated)
	priority := testwait.Receive(t, "the priority write to commit", priorityEvent)

	requireMigrationsApplied(t, attempts, len(priorityMembersMigrationFiles), "priority_members migrations")
	for _, w := range []struct {
		name string
		step
	}{
		{"the priority write's event and commit", priority},
		{"the issue write's tuple and commit", issueTuple},
	} {
		var pgErr *pgconn.PgError
		switch {
		case errors.As(w.err, &pgErr) && pgErr.Code == "40P01":
			t.Errorf("%s deadlocked (40P01) with the migrations: %v", w.name, w.err)
		case w.err != nil:
			t.Errorf("%s: %v", w.name, w.err)
		}
		t.Logf("%s took %s beside the migrations", w.name, w.took)
		if w.took > priorityWriteWaitBound {
			t.Errorf("%s took %s beside the migrations, want at most %s (priorityWriteWaitBound)", w.name, w.took, priorityWriteWaitBound)
		}
	}
}

// openWriteTx opens a connection of its own to db, which the test's cleanup closes, and begins a
// transaction on it, for the write name names.
func openWriteTx(t *testing.T, ctx context.Context, db *Store, name string) (*pgx.Conn, pgx.Tx) {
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

// migrationAttempt is one attempt of a migration as the runner applies it, and what it answered.
type migrationAttempt struct {
	name string
	err  error
}

// applyMigrationsAsync applies each shipped migration from version from through version through,
// in order, each in one attempt as the runner applies it (applyMigrationOnce), in a goroutine,
// stopping at the first that fails, and sends the attempts on the channel it answers once done.
func applyMigrationsAsync(t *testing.T, ctx context.Context, db *Store, from, through int) chan []migrationAttempt {
	t.Helper()
	migrations := shippedMigrations(t)
	migrated := make(chan []migrationAttempt, 1)
	go func() {
		var attempts []migrationAttempt
		for _, migration := range migrations {
			if migration.Version < from || migration.Version > through {
				continue
			}
			err := db.applyMigrationOnce(ctx, migrations, migration)
			attempts = append(attempts, migrationAttempt{migration.Name, err})
			if err != nil {
				break
			}
		}
		migrated <- attempts
	}()
	return migrated
}

// requireMigrationsApplied fails t for each attempt that gave up on its lock wait (55P03),
// deadlocked (40P01) or failed otherwise beside the two writes, and where fewer than want of the
// migrations kind names applied.
func requireMigrationsApplied(t *testing.T, attempts []migrationAttempt, want int, kind string) {
	t.Helper()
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
	if applied != want {
		t.Errorf("%d of the %d %s applied", applied, want, kind)
	}
}
