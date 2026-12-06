package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
// status move's too, which fired no trigger since it was written before 20261206010101.
//
// It stays serial: it holds a wall-clock bound, the span from a write's commit to its return, which
// other tests' load on the same server could stretch.
//
// Negative control: the trigger created in 20261206010100 beside the columns, in place of
// 20261206010101: its attempt holds priority_members ACCESS EXCLUSIVE while it waits for issues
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

// TestThePriorityMembersOrderMigrationsApplyBesideIssueWrites applies the three transactional
// migrations of the order priority_members stores (20261206095642 to 20261206095644), each in one
// attempt as the runner applies it (applyMigrationOnce), while two writes of issues are open: an
// issue write that inserts an issue under a member issue, whose deferred recompute writes
// priority_members at its commit, and a rank move of that member issue, as a write of the board's
// order makes. The columns' migration takes priority_members, which neither write holds before its
// commit, so it does not wait for them; the rank trigger's migration waits for both behind their
// hold of issues, and each commits beside it, its recompute writing priority_members, which no
// migration then holds. The test fails where any migration's attempt gives up on its lock wait
// (55P03) or deadlocks (40P01), where a write deadlocks, and where either write's commit waits past
// priorityWriteWaitBound. The fill of the order then runs, once both writes, which began before its
// migration, have ended, and each row holds its issue's rank and creation time: the rank move's too,
// which fired no trigger since it was written before 20261206095643.
//
// It stays serial: it holds a wall-clock bound, the span from a write's commit to its return, which
// other tests' load on the same server could stretch.
//
// Negative control: the rank trigger created in 20261206095642 beside the columns, in place of
// 20261206095643: its attempt holds priority_members ACCESS EXCLUSIVE while it waits for issues
// behind the two writes, and the issue write's commit waits for priority_members behind it, until
// the attempt gives up after 500 ms with 55P03.
func TestThePriorityMembersOrderMigrationsApplyBesideIssueWrites(t *testing.T) {
	// Not parallel: it holds priorityWriteWaitBound, the span from a write's commit to its return,
	// which the parallel tests' load on the same server could stretch.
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
	writers := []int{int(rankConn.PgConn().PID()), int(issueConn.PgConn().PID())}

	migrated := applyMigrationsAsync(t, ctx, db, priorityMembersOrderVersion, priorityMembersOrderFillVersion)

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
	}{{"the rank move's commit", rankWrite}, {"the issue write's commit", issueWrite}} {
		start := time.Now()
		err := write.tx.Commit(ctx)
		steps = append(steps, step{write.name, time.Since(start), err})
	}
	attempts := testwait.Receive(t, "the order's migrations to end", migrated)

	requireMigrationsApplied(t, attempts, len(priorityMembersOrderMigrationFiles), "order's migrations")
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

// inFlightIndexVersion is 20261206010103_issues_in_flight, the concurrent build of the partial index
// of the open issues in flight that the priorities read over the stored fields reads.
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
