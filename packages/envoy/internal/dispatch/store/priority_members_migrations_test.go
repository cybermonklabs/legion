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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// theRunnersPause reads the pause the runner has armed on fake between two attempts at a
// migration - a deadline at retryPause(attempt) from the fake's moment, for an attempt before the
// last - and moves the fake to it when move is true, so the runner makes its next attempt. It
// answers that pause, and zero where the runner has armed none. The reading and the move are one
// hold of the fake's lock (clocktest.Fake.SetWhen), so no timer is armed between them.
//
// The runner arms such a pause only once an attempt has returned a lock timeout (SQLSTATE 55P03)
// and rolled back, holding nothing, so the arming is the fact that the attempt gave up at the
// server's lock_timeout, and reading it is how a test learns of that without reading a clock. It
// moves the fake to no other deadline: while an attempt runs the lock watch has a tick armed a
// 25th of the attempt's lock_timeout ahead, 200 ms under production's Timeout, and a move to it
// would only have the watch read pg_locks while the attempt waits.
func theRunnersPause(fake *clocktest.Fake, move bool) time.Duration {
	var pause time.Duration
	fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		for attempt := 1; attempt < pgmigrate.LockTimeoutAttempts; attempt++ {
			if due := now.Add(retryPause(attempt)); slices.ContainsFunc(armed, due.Equal) {
				pause = retryPause(attempt)
				return due, move
			}
		}
		return now, false
	})
	return pause
}

// TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders proves that the three
// priority_members migrations apply beside two writes that lock issues and priority_tuples in
// opposite orders, that neither write ever waits on a session that waits on it, and that no
// migration of the set can make such a cycle, each locking at most one of the two tables.
//
// The two writes:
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
// would then wait for the priority write while the priority write waits for it.
//
// The static check comes first and reads no database: pgmigrate.TouchedTables names at most one
// of issues and priority_tuples in each of the three migrations, and a migration that names both
// fails the test by name, as it does for the block embedding migrations
// (TestTheBlockEmbeddingMigrationsLockOneTableEach). TouchedTables is what each migration really
// locks (TestTouchedTablesOfEveryMigrationAreTheTablesItLocks), so this catches the defect the
// scenario below exercises whatever order the server grants the scenario's locks in.
//
// The runner's form: each migration is applied through Locking.RetryLockTimeouts around
// applyMigrationOnce, as applyMigration applies it, so an attempt whose lock wait the migration's
// own 500 ms lock_timeout ends is one the runner tries again and not a verdict of the test. The
// store's lock discipline runs under production's Timeout on a clocktest.Fake (underLocking), so
// the pause between two attempts passes only where the test moves the fake, and the test waits
// out no pause on the wall clock.
//
// The fake moves only where the test holds no write, and only past a pause the runner has armed
// (theRunnersPause). While the test holds the issue write open, a migration waiting behind it can
// give up at the server's lock_timeout, so the step that waits for a migration to wait behind the
// issue write ends on that wait or on the pause the runner arms after such an attempt, and moves
// nothing; the step that waits for the priority write's event ends when that update waits or its
// step has returned, and moves nothing either. The last wait moves the fake, and only once both
// writes' steps have returned: a runner in a pause holds nothing, so no write waits on one, and
// no attempt the move starts falls inside a window where a write of the test is open. Each
// migration therefore makes one attempt while the test holds a write.
//
// The cycle read: every poll after the migrations start reads, in one query, each pair of a
// write's backend and a backend that the write waits on and that waits on the write
// (pg_blocking_pids both ways). Each such pair fails the test once, as a wait cycle between a
// write and a migration, whether or not a lock_timeout then ends it.
//
// No verdict reads a span of real time. What fails the test: an attempt that deadlocked (40P01), a
// migration whose RetryLockTimeouts returned an error, fewer than the three migrations applied, a
// write that failed or deadlocked, a wait cycle, a version the version table does not record, and
// a row either write committed that is not there.
//
// Negative controls: the trigger on priority_tuples moved into 20261203101732, so that one
// migration creates both triggers, makes TouchedTables name issues and priority_tuples in it, and
// the static check fails naming the migration and the two tables; the cycle read fails there too,
// reading the priority write waiting on the migration's backend while that backend waits on the
// priority write, and the runner's first attempt at that migration gives up with 55P03 and its
// second applies. A 700 ms stall of the test before the issue write's step, past the 500 ms
// lock_timeout the migration sets, changes no verdict: the first attempt times out, the runner
// pauses, and the test moves the fake past the pause, after which the migration applies.
func TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	migrations := shippedMigrations(t)
	var priorityMembers []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version >= priorityMembersTableVersion && migration.Version <= priorityMembersFillVersion {
			priorityMembers = append(priorityMembers, migration)
		}
	}
	if len(priorityMembers) != len(priorityMembersMigrationFiles) {
		t.Fatalf("the shipped set holds %d migrations from %d through %d, want the %d of priorityMembersMigrationFiles",
			len(priorityMembers), priorityMembersTableVersion, priorityMembersFillVersion, len(priorityMembersMigrationFiles))
	}
	for _, migration := range priorityMembers {
		tables := pgmigrate.TouchedTables(migration.SQL)
		t.Logf("%s touches %v", migration.Name, tables)
		var both []string
		for _, table := range tables {
			if table == "issues" || table == "priority_tuples" {
				both = append(both, table)
			}
		}
		if len(both) > 1 {
			t.Errorf("%s locks %v: a migration that holds the lock of one of issues and priority_tuples while it waits for the other waits on a writer that waits on it", migration.Name, both)
		}
	}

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
	const appendAdvances = `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', $1, 'advances', 'priority', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`

	priorityConn, priorityWrite := open("priority write")
	if _, err := priorityWrite.Exec(ctx, appendAdvances, "PMLO-1", "lock-order-a"); err != nil {
		t.Fatalf("the priority write's tuple: %v", err)
	}
	issueConn, issueWrite := open("issue write")
	if _, err := issueWrite.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('PMLO-2', 'PMLO', 2, 'Child', 'PMLO-1', '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("the issue write's issue: %v", err)
	}
	priorityPID, issuePID := priorityConn.PgConn().PID(), issueConn.PgConn().PID()

	// readTheCycles reads each pair of one of the two writes and a session it waits on that waits
	// on it, and fails the test once for each pair it has not seen. pg_blocking_pids reads the
	// lock queue both ways, so the pair is the cycle itself and no clock says it is one.
	writeNames := map[int32]string{int32(priorityPID): "the priority write", int32(issuePID): "the issue write"}
	writePIDs := []int32{int32(priorityPID), int32(issuePID)}
	cycles := map[[2]int32]bool{}
	readTheCycles := func() {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select w.pid, b.pid
			from unnest($1::int[]) as w(pid)
			cross join lateral unnest(pg_blocking_pids(w.pid)) as b(pid)
			where w.pid = any(pg_blocking_pids(b.pid))
		`, writePIDs)
		if err != nil {
			t.Fatalf("read the wait cycles of the two writes: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var waiter, blocker int32
			if err := rows.Scan(&waiter, &blocker); err != nil {
				t.Fatalf("scan a wait cycle of the two writes: %v", err)
			}
			if pair := [2]int32{waiter, blocker}; !cycles[pair] {
				cycles[pair] = true
				t.Errorf("%s (backend %d) waits on backend %d, which waits on it: a wait cycle between a write and a migration", writeNames[waiter], waiter, blocker)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate the wait cycles of the two writes: %v", err)
		}
	}

	fake := underLocking(db, 0)
	type attempt struct {
		name   string
		number int
		err    error
	}
	attempted := make(chan attempt, len(priorityMembers)*pgmigrate.LockTimeoutAttempts)
	type applied struct {
		name string
		err  error
	}
	migrated := make(chan []applied, 1)
	go func() {
		var results []applied
		for _, migration := range priorityMembers {
			number := 0
			err := db.locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				number++
				err := db.applyMigrationOnce(ctx, migrations, migration)
				attempted <- attempt{migration.Name, number, err}
				return err
			})
			results = append(results, applied{migration.Name, err})
			if err != nil {
				break
			}
		}
		migrated <- results
	}()

	migrationsEnded := false
	behind := testwait.Until(t, "a migration to wait behind the issue write, or the runner to arm its pause after an attempt that waited behind it until the server's lock_timeout", func() (string, bool) {
		readTheCycles()
		if len(migrated) == 1 {
			migrationsEnded = true
			return "the migrations ended", true
		}
		if pause := theRunnersPause(fake, false); pause != 0 {
			return fmt.Sprintf("an attempt waited behind the issue write until its lock_timeout, and the runner armed its %s pause", pause), true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, issuePID).Scan(&waits); err != nil {
			t.Fatalf("read whether a migration waits behind the issue write: %v", err)
		}
		if waits {
			return "a migration waits behind the issue write", true
		}
		return "no migration waits behind the issue write, and the runner has armed no pause", false
	})
	t.Logf("while the test holds the issue write: %s", behind)
	if migrationsEnded {
		t.Fatalf("the migrations ended before any waited behind the issue write, so the writes no longer overlap them: %+v", <-migrated)
	}

	priorityEvent := make(chan error, 1)
	go func() {
		_, err := priorityWrite.Exec(ctx, `update issues set last_seq = last_seq + 1 where issues.key = $1`, "lock-order-a")
		if err == nil {
			err = priorityWrite.Commit(ctx)
		}
		priorityEvent <- err
	}()
	testwait.Until(t, "the priority write's event to wait or end", func() (bool, bool) {
		readTheCycles()
		if len(priorityEvent) == 1 {
			return true, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, priorityPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the priority write waits: %v", err)
		}
		return waits, waits
	})

	issueTuple := make(chan error, 1)
	go func() {
		_, err := issueWrite.Exec(ctx, appendAdvances, "PMLO-2", "lock-order-b")
		if err == nil {
			err = issueWrite.Commit(ctx)
		}
		issueTuple <- err
	}()

	var results []applied
	var priorityErr, issueErr error
	priorityEnded, issueEnded := false, false
	testwait.Until(t, "the three migrations and both writes to end, the test moving the store's clock past each pause the runner arms between two attempts once neither write of its own is open", func() (string, bool) {
		readTheCycles()
		if !migrationsEnded {
			select {
			case results = <-migrated:
				migrationsEnded = true
			default:
			}
		}
		if !priorityEnded {
			select {
			case priorityErr = <-priorityEvent:
				priorityEnded = true
			default:
			}
		}
		if !issueEnded {
			select {
			case issueErr = <-issueTuple:
				issueEnded = true
			default:
			}
		}
		var left []string
		if !migrationsEnded {
			left = append(left, "the migrations")
		}
		if !priorityEnded {
			left = append(left, "the priority write's event and commit")
		}
		if !issueEnded {
			left = append(left, "the issue write's tuple and commit")
		}
		if len(left) == 0 {
			return "the migrations and both writes ended", true
		}
		if priorityEnded && issueEnded {
			if pause := theRunnersPause(fake, true); pause != 0 {
				return fmt.Sprintf("moved the store's clock past the runner's %s pause between two attempts; still running: %v", pause, left), false
			}
		}
		return fmt.Sprintf("still running: %v; armed on the store's clock: %v", left, fake.Armed()), false
	})

	close(attempted)
	for a := range attempted {
		var pgErr *pgconn.PgError
		switch {
		case a.err == nil:
			t.Logf("%s applied on attempt %d beside both writes", a.name, a.number)
		case errors.As(a.err, &pgErr) && pgErr.Code == "40P01":
			t.Errorf("%s deadlocked (40P01) with the two writes on attempt %d: %v", a.name, a.number, a.err)
		case errors.As(a.err, &pgErr) && pgErr.Code == "55P03":
			t.Logf("%s gave up on its lock wait (55P03) on attempt %d, and the runner tried it again: %v", a.name, a.number, a.err)
		default:
			t.Logf("%s failed on attempt %d: %v", a.name, a.number, a.err)
		}
	}
	applies := 0
	for _, r := range results {
		if r.err != nil {
			t.Errorf("apply %s beside the two writes: %v", r.name, r.err)
			continue
		}
		applies++
	}
	if applies != len(priorityMembersMigrationFiles) {
		t.Errorf("%d of the %d priority_members migrations applied", applies, len(priorityMembersMigrationFiles))
	}
	for _, w := range []struct {
		name string
		err  error
	}{
		{"the priority write's event and commit", priorityErr},
		{"the issue write's tuple and commit", issueErr},
	} {
		var pgErr *pgconn.PgError
		switch {
		case errors.As(w.err, &pgErr) && pgErr.Code == "40P01":
			t.Errorf("%s deadlocked (40P01) with the migrations: %v", w.name, w.err)
		case w.err != nil:
			t.Errorf("%s: %v", w.name, w.err)
		}
	}
	for _, migration := range priorityMembers {
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, migration.Version).Scan(&recorded); err != nil {
			t.Fatalf("read schema_migrations: %v", err)
		}
		if !recorded {
			t.Errorf("schema_migrations does not record %d, %s's version", migration.Version, migration.Name)
		}
	}
	var childIssue, priorityAdvances, issueAdvances bool
	if err := db.Pool.QueryRow(ctx, `
		select exists (select from issues where key = 'PMLO-2'),
		       exists (select from priority_tuples where from_id = 'PMLO-1' and to_id = 'lock-order-a'),
		       exists (select from priority_tuples where from_id = 'PMLO-2' and to_id = 'lock-order-b')
	`).Scan(&childIssue, &priorityAdvances, &issueAdvances); err != nil {
		t.Fatalf("read what the two writes committed: %v", err)
	}
	if !priorityAdvances {
		t.Error("priority_tuples holds no tuple of the priority write: its transaction did not commit")
	}
	if !childIssue || !issueAdvances {
		t.Errorf("the issue write committed its issue = %t and its tuple = %t, want both: its transaction did not commit", childIssue, issueAdvances)
	}
}
