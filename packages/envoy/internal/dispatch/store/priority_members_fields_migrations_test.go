package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The first and the last of the migrations of the fields priority_members stores: the columns
// and the recompute that writes them, then the triggers on issues with the title's lock, then the
// fill's progress row. priorityMembersTwinVersion is the first of the two migrations before them
// that twin the triggers on priority_tuples and on issue_components, so every twin exists by the
// commit that makes a trigger take the lock shared.
const (
	priorityMembersTwinVersion       = 20261206010000
	priorityMembersFieldsVersion     = 20261206010100
	priorityMembersFieldsFillVersion = 20261206010102
)

// priorityMembersFieldsMigrationFiles are the three migrations of the stored fields, in the order
// a runner applies them: the columns' migration takes ACCESS EXCLUSIVE on priority_members for its
// catalog write, the trigger's SHARE ROW EXCLUSIVE on issues, and the fill's progress row locks no
// existing table.
var priorityMembersFieldsMigrationFiles = []migrationLockSpec{
	{"20261206010100_priority_members_fields.up.sql", map[string][]string{"priority_members": {"AccessExclusiveLock"}},
		"set and alter table and create function", []string{"priority_members"}},
	{"20261206010101_priority_members_fields_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}},
		"set and create trigger and create function", []string{"issues"}},
	{"20261206010102_priority_members_fields_fill.up.sql", map[string][]string{}, "", []string{"priority_members_fields_fill"}},
}

// priorityMembersLockedMigrationFiles are the migrations of the twins on priority_tuples and on
// issue_components, which take SHARE ROW EXCLUSIVE on their one table each, and after them the
// three migrations of the stored fields, in the order a runner applies them.
var priorityMembersLockedMigrationFiles = append([]migrationLockSpec{
	{"20261206010000_priority_tuples_priority_members_exclusive.up.sql", map[string][]string{"priority_tuples": {"ShareRowExclusiveLock"}},
		"set and create function and create trigger", []string{"priority_tuples"}},
	{"20261206010001_issue_components_priority_members_exclusive.up.sql", map[string][]string{"issue_components": {"ShareRowExclusiveLock"}},
		"set and create trigger", []string{"issue_components"}},
}, priorityMembersFieldsMigrationFiles...)

// The first and the last of the transactional migrations of the order priority_members stores
// (the rank and the creation time a page of one priority's issues is read in): the columns, the
// recompute that writes them and the rank trigger's function, then the rank trigger on issues, then
// the fill's progress row. The index after them (priorityMembersOrderIndexVersion) is built
// concurrently, outside any transaction, and is held by its own test.
const (
	priorityMembersOrderVersion     = 20261206095642
	priorityMembersOrderFillVersion = 20261206095644
)

// priorityMembersOrderMigrationFiles are the three transactional migrations of the stored order, in
// the order a runner applies them: the columns' migration takes ACCESS EXCLUSIVE on
// priority_members for its catalog write, the rank trigger's SHARE ROW EXCLUSIVE on issues, and the
// fill's progress row locks no existing table.
var priorityMembersOrderMigrationFiles = []migrationLockSpec{
	{"20261206095642_priority_members_order.up.sql", map[string][]string{"priority_members": {"AccessExclusiveLock"}},
		"set and alter table and create function", []string{"priority_members"}},
	{"20261206095643_priority_members_rank_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}},
		"set and create trigger", []string{"issues"}},
	{"20261206095644_priority_members_order_fill.up.sql", map[string][]string{}, "", []string{"priority_members_order_fill"}},
}

// TestPriorityMembersFieldsMigrationsLockOneTableEach proves that the migrations of the twins on
// priority_tuples and on issue_components, each of the three migrations of the fields
// priority_members stores after them, and each of the three transactional migrations of the order it
// stores, lock one existing table at most above ACCESS SHARE, and wait for no reader of issues,
// priority_tuples or issue_components, the tables every writer of priority_members and
// issue_resolved writes first: by reading pg_locks while a reader holds the three, and by
// pgmigrate's own census under a 1-byte table limit (requireMigrationsTakeNoAccessExclusiveLock says
// how). It holds the modes above ACCESS SHARE on each existing table to the migration's exact set:
// SHARE ROW EXCLUSIVE on priority_tuples for 20261206010000 and on issue_components for
// 20261206010001, ACCESS EXCLUSIVE on priority_members for 20261206010100 and 20261206095642, which
// add their columns in the catalog alone and so hold it for that write, SHARE ROW EXCLUSIVE on
// issues for 20261206010101, whose replacement of events_session_title locks no table, and for
// 20261206095643, and none for 20261206010102 and 20261206095644. The two deploys are read apart,
// each from the version before its first migration, since the concurrent index builds between them
// (20261206010103, 20261206023335 to 20261206023337) run outside any transaction.
//
// Negative control: an `alter table issues add column zz int;` added to 20261206010100, or to
// 20261206095642, asks ACCESS EXCLUSIVE on issues, which the reader holds, and the test fails
// naming issues and AccessExclusiveLock as soon as that request waits.
func TestPriorityMembersFieldsMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	for _, deploy := range []struct {
		name        string
		first, last int
		specs       []migrationLockSpec
	}{
		{"the_twins_and_the_fields", priorityMembersTwinVersion, priorityMembersFieldsFillVersion, priorityMembersLockedMigrationFiles},
		{"the_order", priorityMembersOrderVersion, priorityMembersOrderFillVersion, priorityMembersOrderMigrationFiles},
	} {
		t.Run(deploy.name, func(t *testing.T) {
			t.Parallel()
			requireMigrationsTakeNoAccessExclusiveLock(t, deploy.first, deploy.last, deploy.specs, []string{"issues", "priority_tuples", "issue_components"})
		})
	}
}

// TestThePriorityMembersFieldsMigrationsApplyBesideIssueWrites proves that the three fields
// migrations apply beside an issue insertion and a status move without a wait cycle.
// Each migration must touch at most one of priority_members and issues (pgmigrate.TouchedTables).
// This static check rejects a migration that could hold one table while waiting for the other,
// regardless of the order in which PostgreSQL grants the locks.
//
// Both writes start on issues before the migrations start, and only their commits remain.
// requireMigrationsApplyBesideWritesInBothLockOrders requires opposite lock orders and a second
// statement in each write, so it does not fit this scenario. This test reuses openWriteTx,
// underLocking and theRunnersPause without adding statements to either write.
// The columns' migration takes priority_members, which neither write holds before its commit.
// The trigger migration waits behind both writes' holds on issues.
// The issue insertion's deferred recompute writes priority_members at commit, with no migration
// then holding that table.
//
// Every migration runs through Locking.RetryLockTimeouts around applyMigrationOnce.
// An attempt's lock timeout (55P03) is retried, not failed. The store uses production's Timeout
// and threeAttempts' retry budget on a clocktest.Fake, which moves only past an armed retry pause
// after both writes end.
// Every poll during the concurrent steps reads pg_blocking_pids in both directions.
// A wait cycle, a deadlock (40P01), a final runner error, or a missing application or version
// record fails the test. No verdict measures real time, and no wait has a bound of its own.
// Both writes must commit their effects. FillPriorityMembersFields then runs and checks each
// row's exact status, including the status move written before 20261206010101's trigger exists.
//
// Negative control: move 20261206010101's trigger into the columns migration 20261206010100.
// The two-table check rejects this independently of scheduling.
// The cycle check alone rejects it only when the cycle forms and is observed before the first
// attempt's 500 ms lock_timeout. If that timeout ends the attempt first, the runner retries after
// both writes end, when no cycle forms.
func TestThePriorityMembersFieldsMigrationsApplyBesideIssueWrites(t *testing.T) {
	t.Parallel()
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
	requirePriorityMembersMigrationsBesideWrites(t, ctx, db,
		priorityMembersFieldsVersion, priorityMembersFieldsFillVersion, len(priorityMembersFieldsMigrationFiles),
		[]priorityMembersMigrationWrite{
			{"the status move", statusConn, statusWrite, `select exists (select from issues where key = 'PMFF-1' and status = 'in_progress')`},
			{"the issue write", issueConn, issueWrite, `select exists (select from issues where key = 'PMFF-2' and parent_key = 'PMFF-1' and status = 'needs_review')`},
		})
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

// TestThePriorityMembersOrderMigrationsApplyBesideIssueWrites holds the order migrations
// (20261206095642 to 20261206095644) to the same lock-cycle, retry and committed-write checks as
// the fields migrations (requirePriorityMembersMigrationsBesideWrites), beside an issue insertion
// and a rank move. The order fill then writes each member's rank and creation time, including the
// rank moved before 20261206095643's trigger existed.
//
// Negative control: move 20261206095643's rank trigger into the columns migration 20261206095642.
// The two-table check rejects this independently of scheduling, as for the fields migrations.
func TestThePriorityMembersOrderMigrationsApplyBesideIssueWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, priorityMembersOrderVersion))
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PMOR', 'Order lock order', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('PMOR-1', 'PMOR', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		 values ('issue', 'PMOR-1', 'advances', 'priority', 'order-a', now(), '{"kind":"user","id":"alice"}', 0, true)`,
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the store: %v", err)
		}
	}

	rankConn, rankWrite := openWriteTx(t, ctx, db, "rank move")
	if _, err := rankWrite.Exec(ctx, `update issues set rank = '00000009' where key = 'PMOR-1'`); err != nil {
		t.Fatalf("the rank move: %v", err)
	}
	issueConn, issueWrite := openWriteTx(t, ctx, db, "issue write")
	if _, err := issueWrite.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, status, created_by, rank)
		values ('PMOR-2', 'PMOR', 2, 'Child', 'PMOR-1', 'needs_review', '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("the issue write's issue: %v", err)
	}
	requirePriorityMembersMigrationsBesideWrites(t, ctx, db,
		priorityMembersOrderVersion, priorityMembersOrderFillVersion, len(priorityMembersOrderMigrationFiles),
		[]priorityMembersMigrationWrite{
			{"the rank move", rankConn, rankWrite, `select exists (select from issues where key = 'PMOR-1' and rank = '00000009')`},
			{"the issue write", issueConn, issueWrite, `select exists (select from issues where key = 'PMOR-2' and parent_key = 'PMOR-1' and status = 'needs_review')`},
		})
	if _, err := db.FillPriorityMembersOrder(ctx); err != nil {
		t.Fatalf("fill the order after the migrations: %v", err)
	}
	rows, err := db.Pool.Query(ctx, `
		select m.issue_key, m.rank, i.rank, m.created_at = i.created_at
		from priority_members m join issues i on i.key = m.issue_key
		where m.priority_id = 'order-a'
		order by m.issue_key`)
	if err != nil {
		t.Fatalf("read the rows of order-a: %v", err)
	}
	type orderRow struct {
		key, issueRank string
		rank           *string
		createdAt      *bool
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (orderRow, error) {
		var r orderRow
		return r, row.Scan(&r.key, &r.rank, &r.issueRank, &r.createdAt)
	})
	if err != nil {
		t.Fatalf("read the rows of order-a: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("order-a has %d rows after the fill, want PMOR-1's and PMOR-2's: %+v", len(stored), stored)
	}
	for _, r := range stored {
		if r.rank == nil || *r.rank != r.issueRank || r.createdAt == nil || !*r.createdAt {
			t.Errorf("after the fill, the row of %s stores rank %v (its issue's %s), creation time equal %v, want its issue's", r.key, r.rank, r.issueRank, r.createdAt)
		}
	}
	if stored[0].issueRank != "00000009" {
		t.Errorf("PMOR-1 holds rank %s after the rank move committed, want 00000009", stored[0].issueRank)
	}
}

// priorityMembersMigrationWrite is an open write whose commit runs beside the fields or order
// migrations: its connection identifies its backend, and committed reads the effects it must keep.
type priorityMembersMigrationWrite struct {
	name      string
	conn      *pgx.Conn
	tx        pgx.Tx
	committed string
}

// requirePriorityMembersMigrationsBesideWrites applies the shipped migrations from first through
// last beside writes, checking the one-table rule, wait cycles, retries, version records and each
// write's committed effects. Only an armed retry pause moves the store's fake clock, and only
// after every write has ended.
func requirePriorityMembersMigrationsBesideWrites(t *testing.T, ctx context.Context, db *Store, first, last, wantMigrations int, writes []priorityMembersMigrationWrite) {
	t.Helper()
	migrations := shippedMigrations(t)
	var set []pgmigrate.Migration
	for _, migration := range migrations {
		if migration.Version >= first && migration.Version <= last {
			set = append(set, migration)
		}
	}
	if len(set) != wantMigrations {
		t.Fatalf("the shipped set holds %d migrations from %d through %d, want %d",
			len(set), first, last, wantMigrations)
	}
	for _, migration := range set {
		tables := pgmigrate.TouchedTables(migration.SQL)
		t.Logf("%s touches %v", migration.Name, tables)
		if slices.Contains(tables, "priority_members") && slices.Contains(tables, "issues") {
			t.Errorf("%s locks both priority_members and issues: a migration that holds one while it waits for the other can wait on a writer that waits on it", migration.Name)
		}
	}

	writers := make([]int32, len(writes))
	writeNames := make(map[int32]string, len(writes))
	for index, write := range writes {
		pid := int32(write.conn.PgConn().PID())
		writers[index], writeNames[pid] = pid, write.name
	}
	cycles := map[[2]int32]bool{}
	readTheCycles := func() {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select w.pid, b.pid
			from unnest($1::int[]) as w(pid)
			cross join lateral unnest(pg_blocking_pids(w.pid)) as b(pid)
			where w.pid = any(pg_blocking_pids(b.pid))
		`, writers)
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
	behindWrites := testwait.Until(t, "a migration to wait behind the writes of issues, or the runner to arm its retry pause after a lock timeout", func() (string, bool) {
		readTheCycles()
		if len(migrated) == 1 {
			migrationsEnded = true
			return "the migrations ended", true
		}
		if pause := theRunnersPause(fake, false); pause != 0 {
			return fmt.Sprintf("an attempt timed out behind the writes, and the runner armed its %s pause", pause), true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where `+lockwaittest.Waiting+` and pg_blocking_pids(pid) && $1::int[])
		`, writers).Scan(&waits); err != nil {
			t.Fatalf("read whether a migration waits behind the writes: %v", err)
		}
		if waits {
			return "a migration waits behind the writes of issues", true
		}
		return "no migration waits behind the writes, and the runner has armed no retry pause", false
	})
	t.Logf("while both writes are open: %s", behindWrites)
	if migrationsEnded {
		t.Fatalf("the migrations ended before any waited behind the writes of issues, so the writes no longer overlap them: %+v", <-migrated)
	}

	type step struct {
		name string
		err  error
	}
	var steps []step
	for _, write := range writes {
		committed := make(chan error, 1)
		go func() { committed <- write.tx.Commit(ctx) }()
		err := testwait.Until(t, write.name+"'s commit to end while observing wait cycles", func() (error, bool) {
			readTheCycles()
			select {
			case err := <-committed:
				return err, true
			default:
				return nil, false
			}
		})
		steps = append(steps, step{write.name + "'s commit", err})
	}

	// Both commits have returned. Only a retry pause the runner has armed may move the fake.
	var results []applied
	testwait.Until(t, "the migrations to end, moving only armed retry pauses after both writes end", func() (string, bool) {
		readTheCycles()
		select {
		case results = <-migrated:
			return "the migrations ended", true
		default:
		}
		if pause := theRunnersPause(fake, true); pause != 0 {
			return fmt.Sprintf("moved the store's clock past the runner's %s retry pause", pause), false
		}
		return fmt.Sprintf("the migrations still run; armed on the store's clock: %v", fake.Armed()), false
	})

	close(attempted)
	for a := range attempted {
		switch state := ReadSQLState(a.err); {
		case a.err == nil:
			t.Logf("%s applied on attempt %d beside the writes", a.name, a.number)
		case state.Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the two writes on attempt %d: %v", a.name, pgerrcode.DeadlockDetected, a.number, a.err)
		case state.Is(pgerrcode.LockNotAvailable):
			t.Logf("%s gave up on its lock wait (%s) on attempt %d, and the runner tried it again: %v", a.name, pgerrcode.LockNotAvailable, a.number, a.err)
		default:
			t.Logf("%s failed on attempt %d: %v", a.name, a.number, a.err)
		}
	}
	applies := 0
	for _, result := range results {
		if result.err != nil {
			t.Errorf("apply %s beside the two writes: %v", result.name, result.err)
			continue
		}
		applies++
	}
	if applies != wantMigrations {
		t.Errorf("%d of the %d migrations applied", applies, wantMigrations)
	}
	for _, s := range steps {
		switch {
		case ReadSQLState(s.err).Is(pgerrcode.DeadlockDetected):
			t.Errorf("%s deadlocked (%s) with the migrations: %v", s.name, pgerrcode.DeadlockDetected, s.err)
		case s.err != nil:
			t.Errorf("%s: %v", s.name, s.err)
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
	for _, write := range writes {
		var there bool
		if err := db.Pool.QueryRow(ctx, write.committed).Scan(&there); err != nil {
			t.Fatalf("read what %s committed: %v", write.name, err)
		}
		if !there {
			t.Errorf("the rows %s commits are not there (%s): its transaction did not commit", write.name, write.committed)
		}
	}
}

// inFlightIndexVersion is 20261206010103_issues_in_flight, the concurrent build of a partial index
// on issues.
const inFlightIndexVersion = 20261206010103

// aboveShareUpdateExclusive are the table lock modes stronger than SHARE UPDATE EXCLUSIVE, the mode
// a concurrent index build takes on its table: each of them conflicts with the ROW EXCLUSIVE every
// write of the table takes, so a session that holds or asks one holds the table's writers off.
var aboveShareUpdateExclusive = map[string]bool{
	"ShareLock": true, "ShareRowExclusiveLock": true, "ExclusiveLock": true, "AccessExclusiveLock": true,
}

// TestTheInFlightIndexBuildHoldsOffNoWriteOfIssues applies 20261206010103_issues_in_flight as the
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
// 20261206010103_issues_in_flight.up.sql: non-transactional migration must be CREATE INDEX
// CONCURRENTLY IF NOT EXISTS`, this one before it builds anything. Without the marker too, the
// runner applies it as an ordinary migration in its transaction, which asks SHARE on issues behind
// the second session's write, and the test fails naming ShareLock (granted false) and the third
// session's write, which waits behind the build.
func TestTheInFlightIndexBuildHoldsOffNoWriteOfIssues(t *testing.T) {
	t.Parallel()
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: inFlightIndexVersion, index: "issues_in_flight", table: "issues",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('PMIF', 'In-flight index build', 'alice@d.example')`,
			`insert into issues (key, project_key, number, title, status, created_by, rank)
			 values ('PMIF-1', 'PMIF', 1, 'Held by the older write', 'in_progress', '{"kind":"user","id":"alice"}', '00000001'),
			        ('PMIF-2', 'PMIF', 2, 'Written beside the build', 'todo', '{"kind":"user","id":"alice"}', '00000002')`,
		},
		older:  []string{`update issues set status = 'testing' where key = 'PMIF-1'`},
		beside: `update issues set status = 'in_progress' where key = 'PMIF-2'`,
	})
}

// priorityMembersOrderIndexVersion is 20261206095645_priority_members_order_index, the concurrent
// build of the index of each priority's members in the listing's order, which a page of one
// priority's issues reads.
const priorityMembersOrderIndexVersion = 20261206095645

// TestThePriorityPageIndexBuildHoldsOffNoWriteOfPriorityMembers applies
// 20261206095645_priority_members_order_index as the runner applies a marked migration, in one
// attempt on a connection of its own and outside any transaction, while a second session holds an
// uncommitted write of priority_members, as a request's transaction holds one from the moment its
// deferred triggers fire at its commit until the commit ends: a status move of a member issue whose
// trigger (issues_priority_members_fields) the session fires at once (set constraints … immediate),
// so its transaction holds ROW EXCLUSIVE on priority_members. It holds what
// TestTheInFlightIndexBuildHoldsOffNoWriteOfIssues holds of the build of issues_in_flight
// (requireTheConcurrentBuildHoldsOffNoWrite), of this build on priority_members: the build waits
// behind the second session holding SHARE UPDATE EXCLUSIVE on the table and nothing above it; a
// third session's status move of another member, outside any transaction, whose trigger writes that
// member's rows of priority_members at its commit, commits while the build waits; and once the
// second session commits, the build ends, the runner records the migration, and the index is valid
// and ready.
//
// A pass shows that the boot that applies this migration in production waits for a request's open
// write of priority_members and holds off no new one, whichever build makes it. It does not show
// how long the build waits.
//
// Negative control: the same statement without `concurrently` and without the marker, which the
// runner applies as an ordinary migration in its transaction: it asks SHARE on priority_members
// behind the second session's write, and the test fails naming ShareLock (granted false) and the
// third session's write, whose commit waits behind the build.
func TestThePriorityPageIndexBuildHoldsOffNoWriteOfPriorityMembers(t *testing.T) {
	t.Parallel()
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: priorityMembersOrderIndexVersion, index: "priority_members_order", table: "priority_members",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('PMOI', 'Priority page index build', 'alice@d.example')`,
			`insert into issues (key, project_key, number, title, status, created_by, rank)
			 values ('PMOI-1', 'PMOI', 1, 'Held by the older write', 'in_progress', '{"kind":"user","id":"alice"}', '00000001'),
			        ('PMOI-2', 'PMOI', 2, 'Written beside the build', 'todo', '{"kind":"user","id":"alice"}', '00000002')`,
			`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			 values ('issue', 'PMOI-1', 'advances', 'priority', 'page-index', now(), '{"kind":"user","id":"alice"}', 0, true),
			        ('issue', 'PMOI-2', 'advances', 'priority', 'page-index', now(), '{"kind":"user","id":"alice"}', 0, true)`,
		},
		older: []string{
			`update issues set status = 'testing' where key = 'PMOI-1'`,
			`set constraints issues_priority_members_fields immediate`,
		},
		beside: `update issues set status = 'in_progress' where key = 'PMOI-2'`,
	})
}

// concurrentBuild is one marked migration that builds index on table concurrently
// (requireTheConcurrentBuildHoldsOffNoWrite): the statements that seed the table's rows before it,
// the statements of the older write, which leave its transaction holding a lock on the table, and
// the write beside the build, outside any transaction, which writes the table.
type concurrentBuild struct {
	version      int
	index, table string
	seed, older  []string
	beside       string
}

// requireTheConcurrentBuildHoldsOffNoWrite applies build's migration as the runner applies a marked
// migration, in one attempt on a connection of its own and outside any transaction
// (applyMigrationOnce, applyNonTransactionalMigration), while a second session holds build's older
// write uncommitted, as a request's transaction does. A concurrent build waits for every
// transaction that holds a lock on its table when it begins, so the build waits for that one.
//
// Once pg_blocking_pids says a backend of the test's database waits behind the second session,
// which is the build's, it reads that backend's locks on the table in pg_locks, granted or not. It
// fails on each mode above SHARE UPDATE EXCLUSIVE (aboveShareUpdateExclusive), and unless the
// backend holds SHARE UPDATE EXCLUSIVE on the table, which a concurrent build holds while it waits.
// Then a third session runs build's write beside it, outside any transaction, and it holds that the
// write commits rather than queue behind the build (lockwaittest.Waiting), and that the build still
// waits behind the second session once it has. Last, it commits the second session's write and
// holds that the build's attempt ends without an error, that the runner recorded the migration, and
// that the index is valid and ready.
func requireTheConcurrentBuildHoldsOffNoWrite(t *testing.T, build concurrentBuild) {
	t.Helper()
	ctx := context.Background()
	db := openMigratedTestStore(t, migrationBefore(t, build.version))
	for _, statement := range build.seed {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the store: %v", err)
		}
	}
	var relation uint32
	if err := db.Pool.QueryRow(ctx, `select to_regclass($1)::oid`, build.table).Scan(&relation); err != nil {
		t.Fatalf("read the oid of %s: %v", build.table, err)
	}

	olderConn, older := openWriteTx(t, ctx, db, "older write")
	for _, statement := range build.older {
		if _, err := older.Exec(ctx, statement); err != nil {
			t.Fatalf("the older write of %s (%s): %v", build.table, statement, err)
		}
	}
	olderPID := int(olderConn.PgConn().PID())

	built := applyMigrationsAsync(t, ctx, db, build.version, build.version)
	buildPID := testwait.Until(t, "the build of "+build.index+" to wait behind the older write of "+build.table, func() (int, bool) {
		select {
		case attempts := <-built:
			t.Fatalf("the build of %s ended before it waited behind the older write of %s, so nothing of its locks beside a write was read: %+v", build.index, build.table, attempts)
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
		select locktype, mode, granted, relation = $2::oid
		from pg_locks
		where pid = $1 and (not granted or relation = $2::oid)
		order by granted desc, locktype, mode`, buildPID, relation)
	if err != nil {
		t.Fatalf("read the build's locks: %v", err)
	}
	type buildLock struct {
		locktype, mode   string
		granted, onTable bool
	}
	locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (buildLock, error) {
		var l buildLock
		var onTable *bool
		err := row.Scan(&l.locktype, &l.mode, &l.granted, &onTable)
		l.onTable = onTable != nil && *onTable
		return l, err
	})
	if err != nil {
		t.Fatalf("read the build's locks: %v", err)
	}
	var read []string
	holdsShareUpdateExclusive := false
	for _, l := range locks {
		read = append(read, fmt.Sprintf("%s %s on %s=%t granted=%t", l.locktype, l.mode, build.table, l.onTable, l.granted))
		if !l.onTable {
			continue
		}
		if l.mode == "ShareUpdateExclusiveLock" && l.granted {
			holdsShareUpdateExclusive = true
		}
		if aboveShareUpdateExclusive[l.mode] {
			t.Errorf("the build of %s (backend %d) takes %s on %s (granted %t) while it waits behind the older write, above the SHARE UPDATE EXCLUSIVE a concurrent build takes, which holds off every write of %s",
				build.index, buildPID, l.mode, build.table, l.granted, build.table)
		}
	}
	t.Logf("the build of %s (backend %d) waits behind the older write (backend %d), with these locks on %s and these waits: %v", build.index, buildPID, olderPID, build.table, read)
	if !holdsShareUpdateExclusive {
		t.Errorf("the build of %s (backend %d) holds no SHARE UPDATE EXCLUSIVE on %s while it waits behind the older write, which a concurrent build holds: %v", build.index, buildPID, build.table, read)
	}

	writer, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the third session: %v", err)
	}
	t.Cleanup(func() { writer.Close(context.Background()) })
	writerPID := int(writer.PgConn().PID())
	wrote := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, build.beside)
		wrote <- err
	}()
	committed := testwait.Until(t, "the third session's write ("+build.beside+") to commit or to wait on a lock", func() (bool, bool) {
		select {
		case err := <-wrote:
			if err != nil {
				t.Fatalf("the third session's write (%s): %v", build.beside, err)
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
			t.Errorf("the build of %s (backend %d) no longer waits behind the older write once the third session's write committed, so the write did not overlap the build's wait", build.index, buildPID)
		} else {
			t.Logf("the third session's write (%s, backend %d) committed while the build waited behind the older write", build.beside, writerPID)
		}
	} else {
		var blockers []int32
		if err := db.Pool.QueryRow(ctx, `select pg_blocking_pids($1)`, writerPID).Scan(&blockers); err != nil {
			t.Fatalf("read what the third session's write waits behind: %v", err)
		}
		t.Errorf("the third session's write (%s, backend %d) waits on a lock while the build of %s waits behind the older write, behind backends %v (the build is %d): the build holds off a write of %s",
			build.beside, writerPID, build.index, blockers, buildPID, build.table)
	}

	if err := older.Commit(ctx); err != nil {
		t.Fatalf("commit the older write: %v", err)
	}
	attempts := testwait.Receive(t, "the build of "+build.index+" to end", built)
	if !committed {
		if err := testwait.Receive(t, "the third session's write to end", wrote); err != nil {
			t.Errorf("the third session's write (%s), after the older write committed: %v", build.beside, err)
		}
	}
	requireMigrationsApplied(t, attempts, 1, build.index+" migration")
	var recorded, valid, ready bool
	if err := db.Pool.QueryRow(ctx, `
		select exists (select from schema_migrations where version = $1),
		       coalesce((select indisvalid from pg_index where indexrelid = to_regclass($2)), false),
		       coalesce((select indisready from pg_index where indexrelid = to_regclass($2)), false)`,
		build.version, build.index).Scan(&recorded, &valid, &ready); err != nil {
		t.Fatalf("read the index %s and the record of its migration: %v", build.index, err)
	}
	if !recorded || !valid || !ready {
		t.Errorf("after the older write committed, the migration is recorded %t and the index %s is valid %t and ready %t, want all three", recorded, build.index, valid, ready)
	}
}
