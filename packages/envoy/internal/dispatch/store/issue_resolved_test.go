package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The first and the last of issue_resolved's migrations: the table with its triggers on issues,
// then the triggers on issue_components, then the fill's progress row.
const (
	issueResolvedTableVersion = 20261205103100
	issueResolvedFillVersion  = 20261205103102
)

// issueResolvedMigrationFiles are the three migrations of issue_resolved, in the order a runner
// applies them: each trigger migration takes SHARE ROW EXCLUSIVE on its one table and names that
// table alone, and the fill's progress row locks no existing table.
var issueResolvedMigrationFiles = []migrationLockSpec{
	{"20261205103100_issue_resolved.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}},
		"set and create table and create function and create trigger", []string{"issues"}},
	{"20261205103101_issue_resolved_components.up.sql", map[string][]string{"issue_components": {"ShareRowExclusiveLock"}},
		"set and create function and create trigger", []string{"issue_components"}},
	{"20261205103102_issue_resolved_fill.up.sql", map[string][]string{}, "", []string{"issue_resolved_fill"}},
}

// TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables proves that applying the
// three issue_resolved migrations waits for no reader and takes no ACCESS EXCLUSIVE lock on an
// existing table, and that each takes SHARE ROW EXCLUSIVE on one existing table at most, as
// TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables proves of priority_members'
// (requireMigrationsTakeNoAccessExclusiveLock says how).
//
// Negative controls: an `alter table issues add column zz int;` added to 20261205103100 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits; an INSERT statement added to 20261205103100
// removes its catalog-only exemption and fails the 1-byte census check.
func TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, issueResolvedTableVersion, issueResolvedFillVersion, issueResolvedMigrationFiles)
}

// TestTheIssueResolvedMigrationsApplyBesideWritesInBothLockOrders applies the three
// issue_resolved migrations, each in one attempt as the runner applies it (applyMigrationOnce),
// while two writes that lock issue_components and issues in opposite orders are open, as
// TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders does for priority_members'
// (requireMigrationsApplyBesideWritesInBothLockOrders says how):
//
//   - a component write, which inserts an issue's issue_components row and then appends the
//     issue's event, whose append runs `update issues … where issues.key = $1` (events/broker.go);
//   - an issue write, which inserts an issue with a parent and then its issue_components row, as an
//     issue made with its components writes them (api/issue_create.go).
//
// 20261205103100 takes SHARE ROW EXCLUSIVE on issues and 20261205103101 on issue_components, each
// in a migration of its own, so neither holds one table while it waits for the other: once the
// issue write commits, the first applies and lets the component write's event through, and the
// second waits only for that write's commit. A write then waits behind a migration for at most the
// migration's own wait, which the test bounds below the 500 ms lock_timeout each trigger migration
// sets (priorityWriteWaitBound), as R4 of dispatch://INFRA-5609 holds the deploy of #7255 to.
//
// Negative control: one migration that creates the triggers on both tables, 20261205103101's
// function and triggers moved into 20261205103100 and 20261205103101 removed. Its attempt takes
// SHARE ROW EXCLUSIVE on issues and then waits for issue_components behind the component write,
// which waits for issues behind it, and the attempt gives up after 500 ms with 55P03.
func TestTheIssueResolvedMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	// Not parallel: it holds the span from a write's statement to its commit to priorityWriteWaitBound, a wall-clock bound that other tests' load on the same server could stretch.
	const insertComponents = `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Lock order')`
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "issue_resolved",
		first:      issueResolvedTableVersion,
		last:       issueResolvedFillVersion,
		count:      len(issueResolvedMigrationFiles),
		setup: []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('IRLO', 'Lock order', 'alice@d.example')`, nil},
			{"the parent issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('IRLO-1', 'IRLO', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')`, nil},
		},
		held: lockOrderWrite{name: "component write",
			first:  lockOrderStatement{"attachment", insertComponents, []any{"IRLO-1"}},
			second: lockOrderStatement{"event", `update issues set last_seq = last_seq + 1 where issues.key = $1`, []any{"IRLO-1"}}},
		other: lockOrderWrite{name: "issue write",
			first: lockOrderStatement{"issue", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('IRLO-2', 'IRLO', 2, 'Child', 'IRLO-1', '{"kind":"user","id":"alice"}', '00000002')`, nil},
			second: lockOrderStatement{"attachment", insertComponents, []any{"IRLO-2"}}},
	})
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

// TestAnIssueDeleteTakesItsIssueResolvedRow holds issue_resolved's key to issues (on delete
// cascade, 20261205103100): an issue's delete takes the issue's row with it and leaves the row of
// the issue above it, so no row outlives its issue.
func TestAnIssueDeleteTakesItsIssueResolvedRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, issueResolvedFillVersion)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('IRDL', 'Resolved Delete', 'alice@d.example')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, priority, created_by, rank)
		values ('IRDL-1', 'IRDL', 1, 'Root', null, 1, '{"kind":"user","id":"alice"}', '00000001'),
		       ('IRDL-2', 'IRDL', 2, 'Child', 'IRDL-1', null, '{"kind":"user","id":"alice"}', '00000002')
	`); err != nil {
		t.Fatalf("seed issues: %v", err)
	}
	rows := func() []string {
		t.Helper()
		var keys []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(issue_key order by issue_key), '{}') from issue_resolved where issue_key like 'IRDL-%'`).Scan(&keys); err != nil {
			t.Fatalf("read the rows of IRDL: %v", err)
		}
		return keys
	}
	if got := rows(); !slices.Equal(got, []string{"IRDL-1", "IRDL-2"}) {
		t.Fatalf("issue_resolved holds rows %v after the inserts, want IRDL-1 and IRDL-2", got)
	}
	if _, err := database.Pool.Exec(ctx, `delete from issues where key = 'IRDL-2'`); err != nil {
		t.Fatalf("delete IRDL-2: %v", err)
	}
	if got := rows(); !slices.Equal(got, []string{"IRDL-1"}) {
		t.Fatalf("issue_resolved holds rows %v after IRDL-2's delete, want IRDL-1 alone", got)
	}
}
