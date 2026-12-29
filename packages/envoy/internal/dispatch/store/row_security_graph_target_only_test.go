package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

const (
	attributeSecondPullRequest = `update pull_request_heads set issue_key = 'KEYCASE-2' where number = 2`
	moveSecondPullRequest      = `update pull_request_heads set issue_key = 'KEYCASE-3' where number = 2`

	pullRequestTargetMetadata = `array['target_project_keys', 'target_owner_required', 'target_parties',
		'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
		'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed', 'item_words_unread']`

	pullRequestTargetRows = `
		select 'pull_request_heads ' || number as place, to_jsonb(t) as held from pull_request_heads t
		union all select 'ci_workflow_runs ' || run_id, to_jsonb(t) from ci_workflow_runs t
		union all select 'delivery_runs ' || run_id, to_jsonb(t) from delivery_runs t
		union all select 'delivery_run_jobs ' || run_id, to_jsonb(t) from delivery_run_jobs t
		union all select 'delivery_changes ' || kind, to_jsonb(t) from delivery_changes t where kind in ('run', 'run_job')`
)

func seedPullRequestTargets(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	changeRow(t, database, `
		insert into repo_projects (repo, project, created_by) values ('acme/widgets', 'ALPHA', '{"kind":"user","id":"carol"}');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('acme/widgets', 1, 'shared', 'open', 'KEYCASE-1'),
			('acme/widgets', 2, 'shared', 'open', null),
			('acme/widgets', 3, 'alone', 'open', 'KEYCASE-1');
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) values
			(10, 1, 1, 'Acme/Widgets', 'shared', 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), 1, 1, 'shared'),
			(30, 1, 3, 'Acme/Widgets', 'alone', 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), 3, 1, 'alone');
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
			values ('acme/widgets', 20, 'pr_checks', 2, 'shared', now(), now(), 'https://github.com/acme/widgets/actions/runs/20');
		insert into delivery_run_jobs (repo, run_id, name) values ('acme/widgets', 20, 'build')`)
}

func seedMoveIssues(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('KEYCASE-3', 'GAMMA', 3, 'gamma source control', '00000000000000000003', '{"kind":"user","id":"carol"}'),
		('KEYCASE-4', 'BETA', 4, 'beta source control', '00000000000000000004', '{"kind":"user","id":"carol"}')`)
}

// pullRequestTargetProblems compares the stored keys of the seeded rows. The words of these pull requests are unread, so
// only the source rule keeps the rows from a limited member.
func pullRequestTargetProblems(t *testing.T, q Queryer, first, shared, second string) []string {
	t.Helper()
	held := map[string]string{}
	if err := q.QueryRow(t.Context(), `select jsonb_object_agg(place, concat_ws(' ',
		held ->> 'target_project_keys', held ->> 'target_owner_required', held ->> 'target_parties',
		held ->> 'project_key', held ->> 'owner', held ->> 'parties', held ->> 'source_rule_required')) from (`+pullRequestTargetRows+`) stored`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"pull_request_heads 1":     first + ` false [] true`,
		"pull_request_heads 2":     second + ` false [] true`,
		"pull_request_heads 3":     first + ` false [] true`,
		"ci_workflow_runs 10":      shared + ` false [] true`,
		"ci_workflow_runs 30":      first + ` false [] true`,
		"delivery_runs 20":         second + ` false [] true`,
		"delivery_run_jobs 20":     second + ` false [] true`,
		"delivery_changes run":     second + ` false [] true`,
		"delivery_changes run_job": second + ` false [] true`,
	}
	var problems []string
	for _, place := range slices.Sorted(maps.Keys(want)) {
		if held[place] != want[place] {
			problems = append(problems, fmt.Sprintf("%s holds %q, want %q", place, held[place], want[place]))
		}
	}
	return problems
}

func pullRequestTargetSources(t *testing.T, q Queryer) string {
	t.Helper()
	var held string
	if err := q.QueryRow(t.Context(), `select jsonb_agg(held - `+pullRequestTargetMetadata+` order by place)::text from (`+pullRequestTargetRows+`) stored`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestPullRequestTargetsReachEveryRun(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	require := func(when string, q Queryer, shared, second string) {
		t.Helper()
		for _, problem := range pullRequestTargetProblems(t, q, `["SEEDA"]`, shared, second) {
			t.Errorf("%s: %s", when, problem)
		}
	}
	seedPullRequestTargets(t, database)
	seedMoveIssues(t, database)
	settleItems(t, database)
	require("after the inserts", database.Pool, `["SEEDA"]`, `[]`)
	changeRow(t, database, attributeSecondPullRequest)
	settleItems(t, database)
	require("after the late attribution", database.Pool, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)

	before := pullRequestTargetSources(t, database.Pool)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), moveSecondPullRequest); err != nil {
		t.Fatal(err)
	}
	settleItemIn(t, tx, 2)
	require("inside the moving transaction", tx, `["GAMMA", "SEEDA"]`, `["GAMMA"]`)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	require("after the move rolls back", database.Pool, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)
	changeRow(t, database, moveSecondPullRequest)
	settleItems(t, database)
	require("after the move commits", database.Pool, `["GAMMA", "SEEDA"]`, `["GAMMA"]`)
	want := strings.Replace(before, `"issue_key": "KEYCASE-2"`, `"issue_key": "KEYCASE-3"`, 1)
	if after := pullRequestTargetSources(t, database.Pool); after != want {
		t.Errorf("the move changed more than the attribution and the targets: %s, want %s", after, want)
	}
}

func TestPullRequestTargetsShowATableWithoutItsStampOrItsPropagation(t *testing.T) {
	t.Parallel()
	for _, control := range []struct{ name, without, held string }{
		{"runs without their stamp", `drop trigger zz_row_security_stamp on ci_workflow_runs; drop trigger if exists zz_row_security_stamp_unfilled on ci_workflow_runs`, ``},
		{"items that do not propagate", `drop trigger zz_row_security_propagate on pull_request_items; drop trigger zz_row_security_propagate on pull_request_item_heads`, `[] false [] true`},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			changeRow(t, database, control.without)
			seedPullRequestTargets(t, database)
			changeRow(t, database, attributeSecondPullRequest)
			settleItems(t, database)
			problems := pullRequestTargetProblems(t, database.Pool, `["SEEDA"]`, `["SEEDA", "SEEDB"]`, `["SEEDB"]`)
			if want := fmt.Sprintf("ci_workflow_runs 10 holds %q, want %q", control.held, `["SEEDA", "SEEDB"] false [] true`); !slices.Contains(problems, want) {
				t.Errorf("the comparison finds %q, want %q", problems, want)
			}
		})
	}
}
