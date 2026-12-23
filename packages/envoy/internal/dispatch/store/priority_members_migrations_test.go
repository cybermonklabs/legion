package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	priorityMembersTableVersion = 20261203101732
	priorityMembersFillVersion  = 20261203101734
)

type migrationLockSpec struct {
	file                 string
	wantAboveAccessShare map[string][]string
	touched              []string
}

var priorityMembersMigrationFiles = []migrationLockSpec{
	{"20261203101732_priority_members.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}, []string{"issues", "priority_members"}},
	{"20261203101733_priority_members_tuples.up.sql", map[string][]string{"priority_tuples": {"ShareRowExclusiveLock"}}, []string{"priority_tuples"}},
	{"20261203101734_priority_members_fill.up.sql", map[string][]string{}, []string{"priority_members_fill"}},
}

// TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables proves that applying the three
// priority_members migrations waits for no reader and takes no ACCESS EXCLUSIVE lock on an existing
// table, and that each takes SHARE ROW EXCLUSIVE on one existing table at most: by reading
// pg_locks while a reader holds the tables each migration touches.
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
// Negative control: an `alter table issues add column zz int;` added to 20261203101732 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits.
func TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, priorityMembersTableVersion, priorityMembersMigrationFiles, nil)
}

func requireMigrationsTakeNoAccessExclusiveLock(t *testing.T, first int, specs []migrationLockSpec, readerHolds []string) {
	t.Helper()
	ctx := context.Background()
	beforeVersion := migrationBefore(t, first)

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

// TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders proves that the three
// priority_members migrations apply beside two writes that lock issues and priority_tuples in
// opposite orders, that neither write ever waits on a session that waits on it, and that no
// migration of the set locks both tables (requireMigrationsApplyBesideWritesInBothLockOrders says
// how). The two writes:
//
//   - a priority write, which appends tuples to priority_tuples (a priority's attribute and state
//     tuples; the test stands an `advances` tuple in for them, which takes the same ROW EXCLUSIVE
//     lock) and then its event, whose append runs `update issues … where issues.key = $1`
//     (events/broker.go), which takes ROW EXCLUSIVE on issues although an event that no issue owns
//     matches no row;
//   - an issue write, which inserts an issue with a parent (api/issue_create.go) and then its
//     `advances` tuple, which only an issue write appends.
//
// Negative control: 20261203101733's function and trigger, its statements after its `set local`
// lines, moved into 20261203101732, which then creates the triggers on both tables. The two-table
// check fails it on every machine, naming 20261203101732, issues and priority_tuples, since it
// reads the migration's statements and no timing. The cycle read fails it only when the cycle
// forms before the migration's 500 ms lock_timeout ends its first attempt, reading the priority
// write waiting on the migration's backend while that backend waits on the priority write; where
// that attempt gives up first, the second applies with no write open and no cycle forms.
func TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	const appendAdvances = `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', $1, 'advances', 'priority', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "priority_members",
		first:      priorityMembersTableVersion,
		last:       priorityMembersFillVersion,
		count:      len(priorityMembersMigrationFiles),
		tables:     [2]string{"issues", "priority_tuples"},
		setup: []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('PMLO', 'Lock order', 'alice@d.example')`, nil},
			{"the parent issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PMLO-1', 'PMLO', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')
	`, nil},
		},
		held: lockOrderWrite{name: "priority write",
			first:     lockOrderStatement{"tuple", appendAdvances, []any{"PMLO-1", "lock-order-a"}},
			second:    lockOrderStatement{"event", `update issues set last_seq = last_seq + 1 where issues.key = $1`, []any{"lock-order-a"}},
			committed: `select exists (select from priority_tuples where from_id = 'PMLO-1' and to_id = 'lock-order-a')`},
		other: lockOrderWrite{name: "issue write",
			first: lockOrderStatement{"issue", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('PMLO-2', 'PMLO', 2, 'Child', 'PMLO-1', '{"kind":"user","id":"alice"}', '00000002')
	`, nil},
			second:    lockOrderStatement{"tuple", appendAdvances, []any{"PMLO-2", "lock-order-b"}},
			committed: `select exists (select from issues where key = 'PMLO-2') and exists (select from priority_tuples where from_id = 'PMLO-2' and to_id = 'lock-order-b')`},
	})
}

type migrationLockOrder struct {
	projection  string
	first, last int
	count       int
	tables      [2]string
	setup       []lockOrderStatement
	held, other lockOrderWrite
}

type lockOrderWrite struct {
	name          string
	first, second lockOrderStatement
	committed     string
}

type lockOrderStatement struct {
	what      string
	sql       string
	arguments []any
}

func theRunnersPause(fake *clocktest.Fake, move bool) time.Duration {
	var pause time.Duration
	fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		for attempt := 1; attempt < threeAttemptCount; attempt++ {
			if due := now.Add(retryPause(attempt)); slices.ContainsFunc(armed, due.Equal) {
				pause = retryPause(attempt)
				return due, move
			}
		}
		return now, false
	})
	return pause
}

func requireMigrationsApplyBesideWritesInBothLockOrders(t *testing.T, race migrationLockOrder) {
	t.Helper()
	ctx := context.Background()

	migrations := shippedMigrations(t)
	var set []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version >= race.first && migration.Version <= race.last {
			set = append(set, migration)
		}
	}
	if len(set) != race.count {
		t.Fatalf("the shipped set holds %d migrations from %d through %d, want the %d of %s",
			len(set), race.first, race.last, race.count, race.projection)
	}
	for _, migration := range set {
		tables := pgmigrate.TouchedTables(migration.SQL)
		t.Logf("%s touches %v", migration.Name, tables)
		var both []string
		for _, table := range tables {
			if slices.Contains(race.tables[:], table) {
				both = append(both, table)
			}
		}
		if len(both) > 1 {
			t.Errorf("%s locks %v: a migration that holds the lock of one of %s and %s while it waits for the other waits on a writer that waits on it", migration.Name, both, race.tables[0], race.tables[1])
		}
	}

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
	heldPID, otherPID := int32(heldConn.PgConn().PID()), int32(otherConn.PgConn().PID())

	writeNames := map[int32]string{heldPID: "the " + race.held.name, otherPID: "the " + race.other.name}
	writePIDs := []int32{heldPID, otherPID}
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

	db.locking = threeAttempts
	fake := underLocking(db, 0)
	type attempt struct {
		name   string
		number int
		err    error
	}
	attempted := make(chan attempt, len(set)*threeAttemptCount)
	type applied struct {
		name string
		err  error
	}
	migrated := make(chan []applied, 1)
	go func() {
		var results []applied
		for _, migration := range set {
			number := 0
			err := db.locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				number++
				err := db.applyMigrationOnce(ctx, db.locking, migrations, migration)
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
	behind := testwait.Until(t, "a migration to wait behind the "+race.other.name+", or the runner to arm its pause after an attempt that waited behind it until the server's lock_timeout", func() (string, bool) {
		readTheCycles()
		if len(migrated) == 1 {
			migrationsEnded = true
			return "the migrations ended", true
		}
		if pause := theRunnersPause(fake, false); pause != 0 {
			return fmt.Sprintf("an attempt waited behind the %s until its lock_timeout, and the runner armed its %s pause", race.other.name, pause), true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, otherPID).Scan(&waits); err != nil {
			t.Fatalf("read whether a migration waits behind the %s: %v", race.other.name, err)
		}
		if waits {
			return "a migration waits behind the " + race.other.name, true
		}
		return "no migration waits behind the " + race.other.name + ", and the runner has armed no pause", false
	})
	t.Logf("while the test holds the %s: %s", race.other.name, behind)
	if migrationsEnded {
		t.Fatalf("the migrations ended before any waited behind the %s, so the writes no longer overlap them: %+v", race.other.name, <-migrated)
	}

	heldStep := "the " + race.held.name + "'s " + race.held.second.what + " and commit"
	heldSecond := make(chan error, 1)
	go func() {
		_, err := heldWrite.Exec(ctx, race.held.second.sql, race.held.second.arguments...)
		if err == nil {
			err = heldWrite.Commit(ctx)
		}
		heldSecond <- err
	}()
	testwait.Until(t, "the "+race.held.name+"'s "+race.held.second.what+" to wait or end", func() (bool, bool) {
		readTheCycles()
		if len(heldSecond) == 1 {
			return true, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, heldPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the %s waits: %v", race.held.name, err)
		}
		return waits, waits
	})

	otherStep := "the " + race.other.name + "'s " + race.other.second.what + " and commit"
	otherSecond := make(chan error, 1)
	go func() {
		_, err := otherWrite.Exec(ctx, race.other.second.sql, race.other.second.arguments...)
		if err == nil {
			err = otherWrite.Commit(ctx)
		}
		otherSecond <- err
	}()

	var results []applied
	var heldErr, otherErr error
	heldEnded, otherEnded := false, false
	testwait.Until(t, "the "+race.projection+" migrations and both writes to end, the test moving the store's clock past each pause the runner arms between two attempts once neither write of its own is open", func() (string, bool) {
		readTheCycles()
		if !migrationsEnded {
			select {
			case results = <-migrated:
				migrationsEnded = true
			default:
			}
		}
		if !heldEnded {
			select {
			case heldErr = <-heldSecond:
				heldEnded = true
			default:
			}
		}
		if !otherEnded {
			select {
			case otherErr = <-otherSecond:
				otherEnded = true
			default:
			}
		}
		var left []string
		if !migrationsEnded {
			left = append(left, "the migrations")
		}
		if !heldEnded {
			left = append(left, heldStep)
		}
		if !otherEnded {
			left = append(left, otherStep)
		}
		if len(left) == 0 {
			return "the migrations and both writes ended", true
		}
		if heldEnded && otherEnded {
			if pause := theRunnersPause(fake, true); pause != 0 {
				return fmt.Sprintf("moved the store's clock past the runner's %s pause between two attempts; still running: %v", pause, left), false
			}
		}
		return fmt.Sprintf("still running: %v; armed on the store's clock: %v", left, fake.Armed()), false
	})

	close(attempted)
	for a := range attempted {
		switch state := ReadSQLState(a.err); {
		case a.err == nil:
			t.Logf("%s applied on attempt %d beside both writes", a.name, a.number)
		case state.Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the two writes on attempt %d: %v", a.name, pgerrcode.DeadlockDetected, a.number, a.err)
		case state.Is(pgerrcode.LockNotAvailable):
			t.Logf("%s gave up on its lock wait (%s) on attempt %d, and the runner tried it again: %v", a.name, pgerrcode.LockNotAvailable, a.number, a.err)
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
	if applies != race.count {
		t.Errorf("%d of the %d %s migrations applied", applies, race.count, race.projection)
	}
	for _, w := range []struct {
		name string
		err  error
	}{
		{heldStep, heldErr},
		{otherStep, otherErr},
	} {
		switch {
		case ReadSQLState(w.err).Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the migrations: %v", w.name, pgerrcode.DeadlockDetected, w.err)
		case w.err != nil:
			t.Errorf("%s: %v", w.name, w.err)
		}
	}
	for _, migration := range set {
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, migration.Version).Scan(&recorded); err != nil {
			t.Fatalf("read schema_migrations: %v", err)
		}
		if !recorded {
			t.Errorf("schema_migrations does not record %d, %s's version", migration.Version, migration.Name)
		}
	}
	for _, w := range []lockOrderWrite{race.held, race.other} {
		var there bool
		if err := db.Pool.QueryRow(ctx, w.committed).Scan(&there); err != nil {
			t.Fatalf("read what the %s committed: %v", w.name, err)
		}
		if !there {
			t.Errorf("the rows the %s commits are not there (%s): its transaction did not commit", w.name, w.committed)
		}
	}
}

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

type migrationAttempt struct {
	name string
	err  error
}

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
			err := db.applyMigrationOnce(ctx, db.locking, migrations, migration)
			attempts = append(attempts, migrationAttempt{migration.Name, err})
			if err != nil {
				break
			}
		}
		migrated <- attempts
	}()
	return migrated
}

func requireMigrationsApplied(t *testing.T, attempts []migrationAttempt, want int, kind string) {
	t.Helper()
	applied := 0
	for _, a := range attempts {
		switch state := ReadSQLState(a.err); {
		case a.err == nil:
			applied++
			t.Logf("%s applied beside both writes", a.name)
		case state.Is(pgerrcode.LockNotAvailable):
			t.Errorf("%s gave up on its lock wait (%s) beside the two writes: %v", a.name, pgerrcode.LockNotAvailable, a.err)
		case state.Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the two writes: %v", a.name, pgerrcode.DeadlockDetected, a.err)
		default:
			t.Errorf("apply %s beside the two writes: %v", a.name, a.err)
		}
	}
	if applied != want {
		t.Errorf("%d of the %d %s applied", applied, want, kind)
	}
}
