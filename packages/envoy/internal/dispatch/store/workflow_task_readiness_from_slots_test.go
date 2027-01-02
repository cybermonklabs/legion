package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestReadinessIsOwedFromTheIssuesThatHoldASlot runs owe_workflow_task_readiness on one seed before
// and after migration 20270102035900, in both plans that PostgreSQL can choose for it. It owes the
// same whole rows, and it no longer reads the facts of a pull request that no running issue owns.
// The function before the migration is the control: for a push it reads the facts of each one.
func TestReadinessIsOwedFromTheIssuesThatHoldASlot(t *testing.T) {
	t.Parallel()
	const version, foreign, idle, slots = 20270102035900, 500, 1000, 40
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, version))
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
			('acme/widgets', 2, 'h2', 'main', 'open', 'RUN-1', true),
			('acme/widgets', 3, 'h3', 'main', 'open', 'RUN-1', false),
			('acme/widgets', 4, 'h4', 'main', 'open', 'RUN-3', true),
			('acme/widgets', 5, 'h5', 'main', 'open', 'RUN-4', true),
			('acme/widgets', 6, 'h6', 'release', 'open', 'RUN-1', true),
			('acme/widgets', 7, 'h7', 'release', 'open', 'RUN-1', true),
			('acme/widgets', 8, 'h8', 'main', 'open', 'RUN-1', true),
			('acme/other', 9, 'h9', 'main', 'open', 'RUN-1', true),
			('acme/widgets', 9, 'h9', 'main', 'open', null, true),
			('Acme/Widgets', 10, 'h10', 'main', 'open', 'RUN-1', true),
			('acme/widgets', 11, 'h11', 'main', 'open', null, true);
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values
			('acme/widgets', 2, 'RUN-2', 'default/a'), ('acme/widgets', 11, 'RUN-2', 'default/a');
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select 'acme/widgets', n, 'h' || n, jsonb_build_object('head', case n when 8 then 'older' else 'h' || n end,
				'review', 'APPROVED', 'rules', jsonb_build_object('ref', case n when 7 then 'main' end))
			from generate_series(1, 11) n;
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, attribution_complete)
			select 'acme/widgets', n, 'f' || n, 'main', 'open', true from generate_series(101, 100 + %[1]d) n;
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			select 'acme/widgets', n, 'f' || n, '{"review": "APPROVED"}' from generate_series(101, 100 + %[1]d) n`, foreign, idle, slots))
	execFixture(t, ctx, database, "forget what the seed owes", `delete from workflow_task_github_readiness_owed`)
	execFixture(t, ctx, database, "count the rows for the planner",
		`analyze issues, workflow_task_slots, workflow_task_pull_requests, pull_request_heads, pull_request_window_facts`)

	type rowsRead struct{ facts, heads, issues int }
	type call struct {
		name   string
		number int
		base   string
		owes   []string
		most   rowsRead
	}
	owned := rowsRead{facts: 8, heads: 8 + 8, issues: slots + 3 + 8 + 6}
	single := rowsRead{facts: 1, heads: 1, issues: 2}
	calls := []call{
		{"a push to main", 0, "main", []string{"RUN-1 1", "RUN-2 2", "RUN-1 7", "RUN-1 10", "RUN-2 11"}, owned},
		{"another default branch", 0, "", []string{"RUN-1 1", "RUN-2 2", "RUN-1 6", "RUN-1 7", "RUN-1 10", "RUN-2 11"}, owned},
		{"a pull request of a running issue", 6, "", []string{"RUN-1 6"}, single},
		{"a pull request with its attribution incomplete", 3, "", nil, single},
		{"a pull request that no issue owns", 101, "", nil, single},
	}
	run := func(c call, mode string, asRequest bool) (owes, whole []string, read rowsRead) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		exec := func(statement string, arguments ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
				t.Fatalf("%s, %s: %s: %v", c.name, mode, statement, err)
			}
		}
		count := func() (read rowsRead) {
			t.Helper()
			if err := tx.QueryRow(ctx, `select
				sum(seq_tup_read + idx_tup_fetch) filter (where relname = 'pull_request_window_facts'),
				sum(seq_tup_read + idx_tup_fetch) filter (where relname = 'pull_request_heads'),
				sum(seq_tup_read + idx_tup_fetch) filter (where relname = 'issues')
				from pg_stat_xact_user_tables where schemaname = 'public'`).Scan(&read.facts, &read.heads, &read.issues); err != nil {
				t.Fatal(err)
			}
			return read
		}
		exec(`select set_config('plan_cache_mode', $1, true)`, mode)
		if asRequest {
			exec(`alter table issues enable row level security`)
			exec(`select set_config('dispatch.viewer_sees', 'RUN', true), set_config('dispatch.viewer_open', 'true', true)`)
		}
		before := count()
		if asRequest {
			exec(`set local role dispatch_app`)
		}
		exec(`select owe_workflow_task_readiness('acme/widgets', $1, $2)`, c.number, c.base)
		if asRequest {
			exec(`reset role`)
		}
		after := count()
		rows, err := tx.Query(ctx, `select issue_key || ' ' || number, to_jsonb(o)::text from workflow_task_github_readiness_owed o order by number, issue_key`)
		if err != nil {
			t.Fatal(err)
		}
		var key, row string
		if _, err := pgx.ForEachRow(rows, []any{&key, &row}, func() error {
			owes, whole = append(owes, key), append(whole, row)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return owes, whole, rowsRead{after.facts - before.facts, after.heads - before.heads, after.issues - before.issues}
	}

	modes := []string{"force_custom_plan", "force_generic_plan"}
	old := map[string][]string{}
	for _, mode := range modes {
		for _, c := range calls {
			owes, whole, read := run(c, mode, false)
			if !slices.Equal(owes, c.owes) {
				t.Errorf("before the migration, %s, %s: owes %q, want %q", c.name, mode, owes, c.owes)
			}
			if c.number == 0 && read.facts < foreign {
				t.Errorf("before the migration, %s, %s: counted %d rows of facts read, want each of the %d foreign ones: the count proves nothing", c.name, mode, read.facts, foreign)
			}
			old[c.name+mode] = whole
		}
	}
	if err := database.MigrateThrough(ctx, version); err != nil {
		t.Fatal(err)
	}
	for _, mode := range modes {
		for _, c := range calls {
			for _, asRequest := range []bool{false, true} {
				_, whole, read := run(c, mode, asRequest)
				if !slices.Equal(whole, old[c.name+mode]) {
					t.Errorf("%s, %s, as a request %t: owes\n%q\nand before the migration\n%q", c.name, mode, asRequest, whole, old[c.name+mode])
				}
				if read.facts > c.most.facts || read.heads > c.most.heads || read.issues > c.most.issues {
					t.Errorf("%s, %s, as a request %t: read %+v rows, want at most %+v", c.name, mode, asRequest, read, c.most)
				}
			}
		}
	}
}
