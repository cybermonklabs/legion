package delivery

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func seedItemLockHistory(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string) {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	tables := []string{"pull_request_heads", "pull_request_items", "pull_request_item_heads", "merge_window_merge_groups",
		"merge_bot_stagings", "delivery_runs", "branch_commits", "merge_window_repositories", "ci_workflow_runs"}
	for _, table := range tables {
		exec(`alter table ` + table + ` disable trigger user`)
	}
	const head = `md5('h' || n) || '00000000'`
	exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/gadgets', 'main', 'tip', '{}', now())`)
	exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source, event_at)
		select 'acme/gadgets', n, ` + head + `, 'work', 'main', 'merged', 'the work', 'none', now() from generate_series(1, 20000) n`)
	exec(`insert into pull_request_items (repo, number) select 'acme/gadgets', n from generate_series(1, 20000) n`)
	exec(`insert into pull_request_item_heads (repo, number, head_sha, head_ref)
		select 'acme/gadgets', n, case k when 0 then ` + head + ` else md5(n || '/' || k) || '00000000' end, 'work'
		from generate_series(1, 20000) n, generate_series(0, 4) k`)
	exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at, destroyed_at)
		select 'acme/gadgets', 'group-' || n, 'gh-readonly-queue/main/pr-' || n || '-base',
			case when n <= 5001 and n % 10 = 1 then 'landed-' || n else 'group-' || n - 1 end,
			now() - (7000 - n) * interval '1 hour', case when n <= 5000 then now() end from generate_series(1, 5030) n`)
	exec(`insert into branch_commits (repo, branch, sha, on_branch, on_default_branch)
		select 'acme/gadgets', 'main', 'landed-' || n, true, true from generate_series(1, 5001) n where n % 10 = 1`)
	exec(`insert into branch_commits (repo, branch, sha, on_branch, on_default_branch)
		select 'acme/gadgets', 'main', 'group-' || n, true, true from generate_series(1, 5000) n`)
	exec(`insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, event, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
		select n, 1, 'acme/gadgets', ` + head + `, 'pull_request', now(), now(), 1, 1, 'x', true from generate_series(1, 20000) n`)
	exec(`insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, event, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
		select 100000 + n, 1, 'acme/gadgets', 'group-' || n, 'merge_group', now(), now(), 1, 1, 'x', true from generate_series(1, 5030) n`)
	exec(`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
		select 'acme/gadgets', gen_random_uuid(), gen_random_uuid(), 'base',
			jsonb_build_array(jsonb_build_object('number', n, 'lower', '[]'::jsonb), jsonb_build_object('number', n + 1, 'lower', '[]'::jsonb)),
			'[]', 'staging-' || n, now() from generate_series(1, 5000) n`)
	exec(`insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
		select 'acme/gadgets', n * 10 + k, 'pr_checks', case when n % 10 <> 0 then n end, ` + head + `,
			now(), now(), 'https://github.com/acme/gadgets/actions/runs/' || n
		from generate_series(1, 19000) n, generate_series(1, 3) k`)
	exec(`insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url)
		select 'acme/gadgets', 1000000 + n * 10 + k, 'pr_checks', 'group-' || n,
			now(), now(), 'https://github.com/acme/gadgets/actions/runs/g' || n
		from generate_series(1, 5030) n, generate_series(1, 2) k`)
	exec(`set local session_replication_role = replica;
		insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
		select 'GDGT-' || n, gen_random_uuid(), 'acme/gadgets', n, 'main', repeat('b', 40), ` + head + ` from generate_series(1, 20000) n`)
	tables = append(tables, "workflow_task_carried_heads")
	for _, table := range tables {
		exec(`alter table ` + table + ` enable trigger user`)
		exec(`analyze ` + table)
	}
	return database
}

func TestTheLocksOfABatchProbeItsRowsByIndex(t *testing.T) {
	t.Parallel()
	database := seedItemLockHistory(t)
	repos, numbers := make([]string, 100), make([]int, 100)
	for i := range numbers {
		repos[i], numbers[i] = gadgetsRepo, 2001+i
	}
	for _, lock := range []struct {
		name, sql string
		pulls     int
	}{
		{"heads", headsAheadOfDeliveries, 100}, {"items", itemsAheadOfDeliveries, 100}, {"commits", commitsAheadOfDeliveries, 100},
		{"groups", groupsAheadOfDeliveries, 100}, {"stagings", stagingsAheadOfDeliveries, 100}, {"runs", runsAheadOfDeliveries, 100},
		{"carried heads", carriedHeadsAheadOfDeliveries, attributionMovesTogether},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			t.Run(lock.name+"/"+mode, func(t *testing.T) {
				plan := json.RawMessage(explaintest.ExplainBuffered(t, t.Context(), database.Pool,
					explaintest.Statement{SQL: lock.sql, Args: []any{repos[:lock.pulls], numbers[:lock.pulls]}}, mode, "json"))
				for _, table := range []string{"pull_request_heads", "pull_request_items", "pull_request_item_heads",
					"merge_window_merge_groups", "merge_bot_stagings", "delivery_runs", "branch_commits", "ci_workflow_runs", "workflow_task_carried_heads"} {
					if scans := explaintest.ScansWithoutIndexCondOf(t, plan, table); len(scans) != 0 {
						t.Errorf("%s scans %s whole under %s: %v\n%s", lock.name, table, mode, scans, explaintest.Outline(t, plan))
					}
				}
			})
		}
	}
}
