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
	"github.com/sjawhar/envoy/testdbcost"
)

// The first and the last of the stored priority membership's migrations: the table with its
// trigger on issues, then the trigger on priority_tuples, then the fill's progress row.
const (
	priorityMembersTableVersion = 20261203101732
	priorityMembersFillVersion  = 20261203101734
)

// migrationLockSpec is one migration of a projection's set, as
// requireMigrationsTakeNoAccessExclusiveLock holds it: its file, the existing tables it locks above
// ACCESS SHARE with the modes it takes there, the census's TableSizeExemption it earns ("" for one
// that earns none and touches only tables it creates), and the tables pgmigrate.TouchedTables
// reads of it.
type migrationLockSpec struct {
	file                 string
	wantAboveAccessShare map[string][]string
	exemption            string
	touched              []string
}

// priorityMembersMigrationFiles are the three migrations of the stored priority membership, in the
// order a runner applies them: each trigger migration takes SHARE ROW EXCLUSIVE on its one table,
// and the fill's progress row locks no existing table.
var priorityMembersMigrationFiles = []migrationLockSpec{
	{"20261203101732_priority_members.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}},
		"set and create table and create index and create function and create trigger", []string{"issues", "priority_members"}},
	{"20261203101733_priority_members_tuples.up.sql", map[string][]string{"priority_tuples": {"ShareRowExclusiveLock"}},
		"set and create function and create trigger", []string{"priority_tuples"}},
	{"20261203101734_priority_members_fill.up.sql", map[string][]string{}, "", []string{"priority_members_fill"}},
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
	requireMigrationsTakeNoAccessExclusiveLock(t, priorityMembersTableVersion, priorityMembersFillVersion, priorityMembersMigrationFiles, nil)
}

// requireMigrationsTakeNoAccessExclusiveLock holds specs, the migrations first to last of one
// projection in the order a runner applies them, to taking no lock a reader waits behind: for each
// in turn, a second session opens a transaction that reads each existing table of readerHolds, or
// where readerHolds is nil each existing table the migration touches (pgmigrate.TouchedTables), so
// it holds ACCESS SHARE on each, as a long read does, and the migration then runs in a transaction
// on a connection of its own. Once the migration holds a lock that is not granted, or once its
// statements have returned with its transaction still open, the test reads that session's relation
// locks. It fails naming each lock the session was not granted, with its table and mode, and each
// ACCESS EXCLUSIVE lock on an existing table its spec does not want (one that writes the catalog of
// a table no reader holds beside it, as the stored fields' columns do), and it holds the modes above
// ACCESS SHARE on each existing table to the spec's exact set. Then pgmigrate's own census under a
// 1-byte table limit must refuse none of them, each spec's exemption must be the census's, a
// migration that earns none must touch no existing table, and pgmigrate.TouchedTables must read
// each spec's tables.
func requireMigrationsTakeNoAccessExclusiveLock(t *testing.T, first, last int, specs []migrationLockSpec, readerHolds []string) {
	t.Helper()
	ctx := context.Background()
	beforeVersion := migrationBefore(t, first)

	// Part 1: read the migration session's locks while a reader holds the tables it touches.
	db := openMigratedTestStore(t, beforeVersion)
	rows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')
	`)
	if err != nil {
		t.Fatalf("list tables before the migrations from %d: %v", first, err)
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

	for _, spec := range specs {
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
		tables := readerHolds
		if tables == nil {
			tables = pgmigrate.TouchedTables(text)
		}
		for _, table := range tables {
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
			applied <- testdbcost.Migration(t, runner.Config().Database, migrationVersion(spec.file), spec.file, func() error {
				_, err := tx.Exec(ctx, text)
				return err
			})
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
			if mode == "AccessExclusiveLock" && !slices.Contains(spec.wantAboveAccessShare[rel], mode) {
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

	// Part 2: pgmigrate's pre-deploy census with a 1-byte table limit exempts each trigger
	// migration as catalog-only and passes each that touches only tables it creates.
	censusDB := openMigratedTestStore(t, beforeVersion)
	report, err := census(ctx, censusDB.Pool.Config().ConnString(), migrationsThrough(t, last), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Fatalf("the migrations %d to %d were refused by the 1-byte census: %v\n%s", first, last, refusals(report), reportText(report))
	}
	if len(report.Pending) != len(specs) {
		t.Fatalf("pending = %d, want %d (%v)", len(report.Pending), len(specs), report.Pending)
	}
	for at, spec := range specs {
		if spec.exemption == "" {
			for _, tbl := range report.Pending[at].Tables {
				if tbl.Exists {
					t.Errorf("%s touched existing table %s, want only tables it creates", spec.file, tbl.Name)
				}
			}
			continue
		}
		if got := report.Pending[at].TableSizeExemption; got != spec.exemption {
			t.Errorf("%s TableSizeExemption = %q, want %q", spec.file, got, spec.exemption)
		}
	}

	// Part 3: the tables each migration's statements lock above ACCESS SHARE, as the census reads
	// them.
	for _, spec := range specs {
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + spec.file)
		if err != nil {
			t.Fatalf("read %s: %v", spec.file, err)
		}
		if got := pgmigrate.TouchedTables(string(sqlBytes)); !slices.Equal(got, spec.touched) {
			t.Errorf("%s TouchedTables = %v, want %v", spec.file, got, spec.touched)
		}
	}
}

// priorityWriteWaitBound is how long a write may wait on a projection's migrations in
// requireMigrationsApplyBesideWritesInBothLockOrders: priority_members'
// (TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders) and issue_resolved's
// (TestTheIssueResolvedMigrationsApplyBesideWritesInBothLockOrders). It is below the 500 ms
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
	const appendAdvances = `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', $1, 'advances', 'priority', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "priority_members",
		first:      priorityMembersTableVersion,
		last:       priorityMembersFillVersion,
		count:      len(priorityMembersMigrationFiles),
		setup: []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('PMLO', 'Lock order', 'alice@d.example')`, nil},
			{"the parent issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PMLO-1', 'PMLO', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')
	`, nil},
		},
		held: lockOrderWrite{name: "priority write",
			first:  lockOrderStatement{"tuple", appendAdvances, []any{"PMLO-1", "lock-order-a"}},
			second: lockOrderStatement{"event", `update issues set last_seq = last_seq + 1 where issues.key = $1`, []any{"lock-order-a"}}},
		other: lockOrderWrite{name: "issue write",
			first: lockOrderStatement{"issue", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('PMLO-2', 'PMLO', 2, 'Child', 'PMLO-1', '{"kind":"user","id":"alice"}', '00000002')
	`, nil},
			second: lockOrderStatement{"tuple", appendAdvances, []any{"PMLO-2", "lock-order-b"}}},
	})
}

// migrationLockOrder is one projection's migrations, first to last (count of them), and the two
// writes requireMigrationsApplyBesideWritesInBothLockOrders holds open beside them, after the
// setup statements: held, whose first statement takes ROW EXCLUSIVE on the table a later migration
// locks and whose second takes it on the table an earlier one locks, and other, which takes the
// two in the other order.
type migrationLockOrder struct {
	projection  string
	first, last int
	count       int
	setup       []lockOrderStatement
	held, other lockOrderWrite
}

// lockOrderWrite is one write of a migrationLockOrder: its name and its two statements.
type lockOrderWrite struct {
	name          string
	first, second lockOrderStatement
}

// lockOrderStatement is one statement, what it writes, for its failure, and its arguments.
type lockOrderStatement struct {
	what      string
	sql       string
	arguments []any
}

// requireMigrationsApplyBesideWritesInBothLockOrders applies race's migrations, each in one attempt
// as the runner applies it (applyMigrationOnce), while race's two writes are open. Held has run its
// first statement and other its first when the migrations start. Once a migration waits behind
// other, held goes on to its second statement, and once that waits too, other runs its second and
// commits. A migration that held the lock of one of the two tables while it waited for the other
// would then wait for held while held waits for it, until its lock_timeout ended its attempt. It
// fails the test where any migration's attempt gives up on its lock wait (55P03) or deadlocks
// (40P01), where fewer than race.count migrations apply, where a write deadlocks, and where either
// write's step after the migrations started, its statement and its commit, waits past
// priorityWriteWaitBound.
func requireMigrationsApplyBesideWritesInBothLockOrders(t *testing.T, race migrationLockOrder) {
	t.Helper()
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, race.first))
	for _, statement := range race.setup {
		if _, err := db.Pool.Exec(ctx, statement.sql, statement.arguments...); err != nil {
			t.Fatalf("write %s: %v", statement.what, err)
		}
	}

	heldConn, heldWrite := openWriteTx(t, ctx, db, race.held.name)
	if _, err := heldWrite.Exec(ctx, race.held.first.sql, race.held.first.arguments...); err != nil {
		t.Fatalf("the %s's %s: %v", race.held.name, race.held.first.what, err)
	}
	otherConn, otherWrite := openWriteTx(t, ctx, db, race.other.name)
	if _, err := otherWrite.Exec(ctx, race.other.first.sql, race.other.first.arguments...); err != nil {
		t.Fatalf("the %s's %s: %v", race.other.name, race.other.first.what, err)
	}
	heldPID, otherPID := heldConn.PgConn().PID(), otherConn.PgConn().PID()

	migrated := applyMigrationsAsync(t, ctx, db, race.first, race.last)

	behindOther := testwait.Until(t, "a migration to wait behind the "+race.other.name, func() (bool, bool) {
		if len(migrated) == 1 {
			return false, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, otherPID).Scan(&waits); err != nil {
			t.Fatalf("read whether a migration waits behind the %s: %v", race.other.name, err)
		}
		return true, waits
	})
	if !behindOther {
		t.Fatalf("the migrations ended before any waited behind the %s, so the writes no longer overlap them: %+v", race.other.name, <-migrated)
	}

	type step struct {
		took time.Duration
		err  error
	}
	heldSecond := make(chan step, 1)
	go func() {
		start := time.Now()
		_, err := heldWrite.Exec(ctx, race.held.second.sql, race.held.second.arguments...)
		if err == nil {
			err = heldWrite.Commit(ctx)
		}
		heldSecond <- step{time.Since(start), err}
	}()
	testwait.Until(t, "the "+race.held.name+"'s "+race.held.second.what+" to wait or end", func() (bool, bool) {
		if len(heldSecond) == 1 {
			return true, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, heldPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the %s waits: %v", race.held.name, err)
		}
		return waits, waits
	})

	start := time.Now()
	_, err := otherWrite.Exec(ctx, race.other.second.sql, race.other.second.arguments...)
	if err == nil {
		err = otherWrite.Commit(ctx)
	}
	otherSecond := step{time.Since(start), err}

	attempts := testwait.Receive(t, "the "+race.projection+" migrations to end", migrated)
	held := testwait.Receive(t, "the "+race.held.name+" to commit", heldSecond)

	requireMigrationsApplied(t, attempts, race.count, race.projection+" migrations")
	for _, w := range []struct {
		name string
		step
	}{
		{"the " + race.held.name + "'s " + race.held.second.what + " and commit", held},
		{"the " + race.other.name + "'s " + race.other.second.what + " and commit", otherSecond},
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
