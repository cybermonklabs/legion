package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAProjectsNewDefaultRepositoryMarksTheSameIssuesAsBefore compares the marks of the function that searches the links of
// the project first with those of the function that its down file brings back. It also waits for the notice that wakes the
// worker of the marks.
func TestAProjectsNewDefaultRepositoryMarksTheSameIssuesAsBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "store the issues of two projects with their pull requests", `
		insert into projects (key, name, default_assignee) values ('WORK', 'Work', 'alice'), ('AWAY', 'Away', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		select project || '-' || number, project, number, 'Work', '{"kind":"user","id":"alice"}', lpad(number::text, 8, '0')
		from (values ('WORK', 9), ('AWAY', 2)) filed(project, count) cross join lateral generate_series(1, count) number;
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, base_ref) values
			('acme/widgets', 1, repeat('a', 40), 'open', 'WORK-1', 'main'),
			('acme/widgets', 3, repeat('a', 40), 'open', 'WORK-3', 'main'),
			('acme/widgets', 7, repeat('a', 40), 'open', 'WORK-7', 'main'),
			('acme/widgets', 8, repeat('a', 40), 'merged', 'WORK-8', 'main'),
			('acme/widgets', 21, repeat('a', 40), 'open', 'AWAY-1', 'main');
		insert into issue_external_links (issue_key, url, kind) values
			('WORK-2', 'https://github.com/acme/widgets/pull/2', 'github_pull_request'),
			('WORK-3', 'https://github.com/acme/widgets/pull/31', 'github_pull_request'),
			('WORK-3', 'https://github.com/acme/widgets/pull/32', 'github_pull_request'),
			('WORK-5', 'https://github.com/acme/widgets/issues/5', 'github_issue'),
			('WORK-6', 'https://github.com/acme/widgets/pull/6', 'github_pull_request'),
			('WORK-9', 'https://github.com/acme/widgets/pull/9/files', 'url'),
			('AWAY-2', 'https://github.com/acme/widgets/pull/22', 'github_pull_request')`)
	execScript(t, ctx, database, "take the project from a link, and clear the marks of the seed", `
		set session_replication_role = replica;
		update issue_external_links set project_key = null where issue_key = 'WORK-6';
		set session_replication_role = origin;
		delete from check_states_owed;
		delete from check_state_pull_scope_owed`)
	const want = "WORK-1=1 WORK-2=1 WORK-3=1 WORK-6=1 WORK-7=1"
	for _, form := range []struct{ name, change string }{
		{"this release", `select`},
		{"the release before", readMigrationText(t, "20270101050000_check_states_owe_project_links_first.down.sql")},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, statement := range []string{
			form.change,
			`select check_scope_owe_issue('WORK-7')`,
			`update projects set default_repo = 'acme/gadgets' where key = 'WORK'`,
		} {
			if _, err := pgxConnOf(tx).PgConn().Exec(ctx, statement).ReadAll(); err != nil {
				t.Fatalf("%s: %v\n%s", form.name, err, statement)
			}
		}
		var unfilled bool
		var owed, scoped string
		if err := tx.QueryRow(ctx, `select exists (select from issue_external_links where issue_key = 'WORK-6' and project_key is null),
				(select string_agg(issue_key || '=' || marks, ' ' order by issue_key) from (select issue_key, count(*) marks from check_states_owed group by 1) owed),
				(select string_agg(issue_key || '=' || marks, ' ' order by issue_key) from (
					select issue_key, count(*) marks from check_state_pull_scope_owed where generation = pg_current_xact_id() group by 1) scoped)`,
		).Scan(&unfilled, &owed, &scoped); err != nil {
			t.Fatal(err)
		}
		if !unfilled {
			t.Error("the link of WORK-6 names its project, so no link without one is searched")
		}
		if owed != want || scoped != want {
			t.Errorf("%s: the new default repository owes the checks of %q, and their pull requests of %q; want %q in both", form.name, owed, scoped, want)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `listen dispatch_check_states_owed`); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, database, "give the project another default repository", `update projects set default_repo = 'acme/gadgets' where key = 'WORK'`)
	if _, err := listener.Conn().WaitForNotification(testwait.Context(t)); err != nil {
		t.Errorf("a project's new default repository wakes nobody for its marks: %v", err)
	}
}
