package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const (
	issueResolvedTableVersion = 20261205103100
	issueResolvedFillVersion  = 20261205103102
)

var issueResolvedMigrationFiles = []migrationLockSpec{
	{"20261205103100_issue_resolved.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}, []string{"issues"}},
	{"20261205103101_issue_resolved_components.up.sql", map[string][]string{"issue_components": {"ShareRowExclusiveLock"}}, []string{"issue_components"}},
	{"20261205103102_issue_resolved_fill.up.sql", map[string][]string{}, []string{"issue_resolved_fill"}},
}

func TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, issueResolvedTableVersion, issueResolvedMigrationFiles, nil)
}

func TestTheIssueResolvedMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	const insertComponents = `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Lock order')`
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "issue_resolved",
		first:      issueResolvedTableVersion,
		last:       issueResolvedFillVersion,
		count:      len(issueResolvedMigrationFiles),
		tables:     [2]string{"issues", "issue_components"},
		setup: []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('IRLO', 'Lock order', 'alice@d.example')`, nil},
			{"the parent issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('IRLO-1', 'IRLO', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')`, nil},
		},
		held: lockOrderWrite{name: "component write",
			first:     lockOrderStatement{"attachment", insertComponents, []any{"IRLO-1"}},
			second:    lockOrderStatement{"event", `update issues set last_seq = last_seq + 1 where issues.key = $1`, []any{"IRLO-1"}},
			committed: `select exists (select from issue_components where issue_key = 'IRLO-1')`},
		other: lockOrderWrite{name: "issue write",
			first: lockOrderStatement{"issue", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ('IRLO-2', 'IRLO', 2, 'Child', 'IRLO-1', '{"kind":"user","id":"alice"}', '00000002')`, nil},
			second:    lockOrderStatement{"attachment", insertComponents, []any{"IRLO-2"}},
			committed: `select exists (select from issues where key = 'IRLO-2') and exists (select from issue_components where issue_key = 'IRLO-2')`},
	})
}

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
		refused := ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState)
		if want := isolation != pgx.ReadCommitted; refused != want {
			t.Errorf("issue_resolved_recompute under %s: refused %t (%v), want refused %t", isolation, refused, err, want)
		}
	}
}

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
