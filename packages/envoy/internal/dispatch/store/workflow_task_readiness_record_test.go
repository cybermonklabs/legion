package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestWorkflowTaskReadinessStartsFromTheTasks runs owe_workflow_task_readiness in both plans that
// PostgreSQL can choose for it. A push owes each pull request of an issue that holds a task slot and
// reads the facts of no other. A pull request is owed again once CI's record of a check that its
// branch requires changes, and not for a check that it does not require.
func TestWorkflowTaskReadinessStartsFromTheTasks(t *testing.T) {
	t.Parallel()
	const foreign, idle, slots = 500, 1000, 40
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "seed pull requests of running and other issues", fmt.Sprintf(`
		set local session_replication_role = replica;
		insert into projects (key, name, default_assignee) values ('RUN', 'Running', 'alice'), ('IDLE', 'Idle', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank, closed_at) values
			('RUN-1', 'RUN', 1, 'Holds a slot', 'in_progress', '{"kind":"user","id":"alice"}', 'a', null),
			('RUN-2', 'RUN', 2, 'Holds a slot', 'in_progress', '{"kind":"user","id":"alice"}', 'b', null),
			('RUN-3', 'RUN', 3, 'Closed', 'done', '{"kind":"user","id":"alice"}', 'c', now()),
			('RUN-4', 'RUN', 4, 'Holds no slot', 'in_progress', '{"kind":"user","id":"alice"}', 'd', null);
		insert into issues (key, project_key, number, title, status, created_by, rank)
			select 'IDLE-' || n, 'IDLE', n, 'Idle', 'backlog', '{"kind":"user","id":"alice"}', 'i' || n from generate_series(1, %[2]d) n;
		insert into workflow_task_slots (issue_key, task_key, task_id) values ('RUN-1', 'default/a', 'a'), ('RUN-1', 'default/b', 'b'),
			('RUN-2', 'default/a', 'a'), ('RUN-3', 'default/a', 'a');
		insert into workflow_task_slots (issue_key, task_key, task_id) select 'IDLE-' || n, 'default/a', 'a' from generate_series(1, %[3]d) n;
		insert into workflow_task_readiness_repositories (repo) values ('acme/widgets');
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', 'tip', '{}', '2027-01-01Z');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_complete) values
			('acme/widgets', 1, 'h1', 'main', 'open', 'RUN-1', true),
			('acme/widgets', 2, 'h2', 'main', 'open', null, true),
			('acme/widgets', 3, 'h3', 'main', 'open', 'RUN-3', true),
			('acme/widgets', 4, 'h4', 'main', 'open', 'RUN-4', true),
			('acme/widgets', 5, 'h5', 'release', 'open', 'RUN-1', true);
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', 2, 'RUN-2', 'default/a');
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select 'acme/widgets', n, 'h' || n, '{"review": "APPROVED", "rules": {"required": ["ci-ok", "deploy"]}}' from generate_series(1, 5) n;
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, attribution_complete)
			select 'acme/widgets', n, 'f' || n, 'main', 'open', true from generate_series(101, 100 + %[1]d) n;
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select 'acme/widgets', n, 'f' || n, '{"review": "APPROVED"}' from generate_series(101, 100 + %[1]d) n`, foreign, idle, slots))
	execFixture(t, ctx, database, "forget what the seed owes", `delete from workflow_task_github_readiness_owed`)
	execFixture(t, ctx, database, "count the rows for the planner",
		`analyze issues, workflow_task_slots, workflow_task_pull_requests, pull_request_heads, pull_request_window_facts`)

	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			exec := func(statement string, arguments ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			facts := func() (read int) {
				t.Helper()
				if err := tx.QueryRow(ctx, `select seq_tup_read + idx_tup_fetch from pg_stat_xact_user_tables
					where schemaname = 'public' and relname = 'pull_request_window_facts'`).Scan(&read); err != nil {
					t.Fatal(err)
				}
				return read
			}
			owes := func(what string, number int, base string, want ...string) {
				t.Helper()
				exec(`update workflow_task_github_readiness_owed set pending = false`)
				exec(`select owe_workflow_task_readiness('acme/widgets', $1, $2)`, number, base)
				rows, err := tx.Query(ctx, `select issue_key || ' ' || number from workflow_task_github_readiness_owed
					where pending order by number, issue_key`)
				if err != nil {
					t.Fatal(err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s: owes %q, want %q", what, got, want)
				}
			}
			exec(`select set_config('plan_cache_mode', $1, true), set_config('session_replication_role', 'replica', true)`, mode)

			before := facts()
			owes("a push to main", 0, "main", "RUN-1 1", "RUN-2 2")
			if read := facts() - before; read > 5 {
				t.Errorf("a push to main: read %d rows of facts, want at most the 5 of the issues' own pull requests", read)
			}
			owes("a push to main that changes nothing", 0, "main")
			owes("another default branch", 0, "", "RUN-1 5")
			owes("a pull request that no issue owns", 101, "")

			run := func(id int, name, status, conclusion string) {
				t.Helper()
				exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id,
						status, conclusion, html_url, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
					values ($1, 1, 'Acme/Widgets', 'h1', $2, 1, 'actions', 0, $3, $4, '', now(), now(), $1, 1, 'fixture')
					on conflict (check_run_id) do update set status = excluded.status, conclusion = excluded.conclusion`, id, name, status, conclusion)
			}
			run(1, "ci-ok", "in_progress", "")
			owes("a required check that starts", 1, "", "RUN-1 1")
			run(1, "ci-ok", "completed", "success")
			owes("a required check that ends", 1, "", "RUN-1 1")
			run(2, "lint", "completed", "failure")
			owes("a check that the branch does not require", 1, "")
			exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at, first_stored_at,
					last_message_at, stream_seq, stream_epoch, delivery)
				values ('Acme/Widgets', 1, 'h1', 'deploy', 1, 'success', now(), now(), now(), 1, 1, 'fixture')`)
			owes("a required commit status", 1, "", "RUN-1 1")
			exec(`update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{head_checks}', '{"commit":"h1","contexts":[]}')
				where repo = 'acme/widgets' and number = 1`)
			owes("the checks that an older server stores", 1, "")
		})
	}
}
