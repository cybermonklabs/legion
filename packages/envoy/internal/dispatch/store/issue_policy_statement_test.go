package store

import (
	"context"
	"slices"
	"testing"
)

func TestTheIssuePolicyReadsTheViewersProjectsOnceAStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	execFixture(t, ctx, system, "seed many issues", `
		insert into projects (key, name, default_assignee) values ('MANY', 'Many', 'alice@example.com'), ('OTHER', 'Other', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
			select 'MANY-' || n, 'MANY', n, 'An issue', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0') from generate_series(1, 40) n`)
	read := func(other string, changes ...string) (rows, calls int) {
		t.Helper()
		tx, err := system.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, statement := range slices.Concat(changes, []string{
			`update projects set visibility = '` + other + `' where key = 'OTHER'`,
			`set local track_functions = 'all'`,
			`set local enable_indexscan = off`, `set local enable_indexonlyscan = off`, `set local enable_bitmapscan = off`,
			`select set_config('dispatch.viewer_sees', 'MANY', true), set_config('dispatch.viewer_open', 'true', true)`,
			`set local role ` + RequestRole,
		}) {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := tx.QueryRow(ctx, `select count(*) from issues`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `reset role`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select coalesce(sum(calls), 0) from pg_stat_xact_user_functions where funcname = 'dispatch_viewer_projects'`).Scan(&calls); err != nil {
			t.Fatal(err)
		}
		return rows, calls
	}
	if rows, calls := read("public"); rows != 40 || calls != 0 {
		t.Errorf("with every project public the policy admitted %d rows over %d reads of the viewer's projects, want 40 over none", rows, calls)
	}
	if rows, calls := read("private"); rows != 40 || calls != 1 {
		t.Errorf("with a private project the policy admitted %d rows over %d reads of the viewer's projects, want 40 over 1", rows, calls)
	}
	if rows, calls := read("private", `alter policy issue_viewer on issues using (project_key = any(dispatch_viewer_projects()))`); rows != 40 || calls < 40 {
		t.Fatalf("a policy with no subquery admitted %d rows over %d reads, want 40 over at least 40: the count does not see a read for each row", rows, calls)
	}
}
