package storetest

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/functionplantest"
)

type triggerWholeRead struct{ table, function, reason, bound string }

var triggerWholeReads = []triggerWholeRead{
	{table: "key_fills", reason: "a propagation asks which tables are being filled", bound: "one row per table with a key fill"},
	{table: "projects", reason: "deciding what an open viewer or a machine may see reads every project", bound: "one row per project, created by a person"},
	{table: "project_privacy_preparations", reason: "the newest preparation of each project decides whether something is private", bound: "one row per change of a project to private, asked by a person"},
	{table: "session_history_complete", reason: "it says from when the history of sessions is whole", bound: "one row"},
	{table: "legion_fences", function: "legion_fence_activation", reason: "the refusal of a process names the first fence and counts all", bound: "one row per project"},
	{table: "qualified_need_activation", function: "qualified_need_track_legacy_instance", reason: "it asks whether the rollout is fenced", bound: "one row"},
	{table: "merge_window_repositories", reason: "it asks whether the table holds any row, and stops at the first", bound: "one row per repository with a merge window"},
	{
		table: "ci_check_map_heads", function: "pull_request_item_heads_row_security_propagate",
		reason: "a new head finds the maps read at its commit, in every spelling of the repository", bound: "one row per repository",
	},
	{
		table: "ci_check_maps", function: "pull_request_item_heads_row_security_propagate",
		reason: "a new head finds the maps read at its commit, in every spelling of the repository",
		bound:  "one row per content of a repository's check map; in a pod 2,000 took 3.7 ms",
	},
	{table: "merge_bot_tree_checks", function: "pull_request_item_heads_row_security_propagate", reason: "no server stores a row in it", bound: "empty"},
	{table: "merge_bot_tree_checks", function: "pull_request_items_row_security_propagate", reason: "no server stores a row in it", bound: "empty"},
	{table: "pull_request_heads", function: "refresh_issue_pull_request_item_claims", reason: movedIssue, bound: movedIssueCost},
	{table: "delivery_pull_requests", function: "refresh_issue_pull_request_item_claims", reason: movedIssue, bound: movedIssueCost},
	{table: "pull_request_items", function: "refresh_issue_pull_request_item_claims", reason: movedIssue, bound: movedIssueCost},
	{
		table: "issue_external_links", function: "check_states_owe_project",
		reason: "a project's new default repository can change the checks of each of its issues that links a pull request", bound: changedProject,
	},
	{
		table: "issue_external_links", function: "check_states_owe_project_approval_requirement",
		reason: "a project's first or last gated step can change the checks of each of its issues that links a pull request", bound: changedProject,
	},
	{table: "event_recipients", function: "event_recipients_truncated", reason: truncated, bound: truncatedRows},
	{table: "event_recipients_catch_up", function: "event_recipients_truncated", reason: truncated, bound: truncatedRows},
	{table: "event_recipients_written", function: "event_recipients_truncated", reason: truncated, bound: truncatedRows},
	{table: "issue_last_event", function: "events_issue_last_event_truncate", reason: truncated, bound: truncatedRows},
	{table: "issue_sessions", function: "events_issue_sessions_truncated", reason: truncated, bound: truncatedRows},
	{table: "issues", function: "search_coverage_truncated", reason: truncated, bound: truncatedRows},
	{table: "search_coverage_deltas", function: "search_coverage_truncated", reason: truncated, bound: truncatedRows},
	{table: "search_coverage_issues", function: "search_coverage_truncated", reason: truncated, bound: truncatedRows},
	{table: "search_upkeep_issues", function: "search_upkeep_truncated", reason: truncated, bound: truncatedRows},
	{table: "issues", function: "search_upkeep_truncated", reason: truncated, bound: truncatedRows},
	{table: "issues", function: "search_upkeep_issue_classes", reason: "it reads every issue where no keys are given: of the triggers, " + truncatedAlone, bound: truncatedRows},
}

const (
	changedProject = "read once when a person changes that setting of a project; in a pod 20,000 links took 0.7 s"

	truncated      = "it follows a truncate, which no server runs"
	truncatedAlone = "only the one after a truncate gives none"
	truncatedRows  = "read once for each truncate"

	movedIssue = "a moved issue finds its pull requests in columns without an index, which each write of a pull request would pay for. " +
		"A new issue must not come here. A plan does not show which branch of a trigger runs, so only TestANewIssueAndANewLinkSearchTheItemsByAnIndex of the package delivery holds that"
	movedIssueCost = "read once by a statement that changes the parent, key or repository of issues, or the default repository of projects; in a pod 20,000 pull requests took 48 to 77 ms"
)

const triggerSearchedRows = `
	insert into projects (key, name, default_assignee) values ('PLAN', 'Plan', 'alice');
	insert into issues (key, project_key, number, title, created_by, rank) values ('PLAN-1', 'PLAN', 1, 'Issue', '{"kind":"user","id":"alice"}', '1');
	insert into issue_external_links (issue_key, url, kind) values ('PLAN-1', 'https://github.com/acme/plan/pull/1', 'url');
	insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ('PLAN-1', 'acme/plan', repeat('a', 40), 1);
	with document as (
		insert into artifacts (project_key, issue_key, slug, name, kind, created_by) values ('PLAN', 'PLAN-1', 'plan', 'Plan', 'doc', '{"kind":"user","id":"alice"}') returning id
	), version as (
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, 'Plan' from document returning id
	) insert into artifact_version_forms (version_id) select id from version on conflict do nothing`

func TestEveryTriggerFunctionFindsItsRowsByIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx, err := Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}()
	if _, err := tx.Exec(ctx, triggerSearchedRows); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
		t.Fatal(err)
	}
	roots, err := functionplantest.TriggerFunctions(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	report, err := functionplantest.Check(ctx, tx, roots)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("planned %d statements in %d functions", report.Statements(), len(report.Functions))
	excused := map[int]bool{}
	for _, fault := range report.Faults {
		place := slices.IndexFunc(triggerWholeReads, func(read triggerWholeRead) bool {
			return fault.Refused == nil && read.table == fault.Table && (read.function == "" || read.function == fault.Function)
		})
		if place < 0 {
			t.Error(fault)
			continue
		}
		excused[place] = true
	}
	for place, read := range triggerWholeReads {
		if read.reason == "" || read.bound == "" {
			t.Errorf("the whole read of %s by %q needs a reason and a bound", read.table, read.function)
		}
		if _, planned := report.Functions[read.function]; planned && !excused[place] {
			t.Errorf("%s no longer reads %s whole: take it out of triggerWholeReads", read.function, read.table)
		}
	}
}
