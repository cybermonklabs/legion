package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestIssueResolvedRecomputeRefusesAFixedSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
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
	database := openTestStore(t)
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
