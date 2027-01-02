package storetest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/functionplantest"
)

type triggerWholeRead struct{ table, function, reason, bound string }

// triggerTextsMadeAtRunTime gives each trigger function that makes a statement's text when it runs the reason why that
// statement reads no table whole. Such a text has no plan before.
var triggerTextsMadeAtRunTime = map[string]string{
	"search_text_versions_inserted": "it updates each row by its whole primary key",
}

var triggerWholeReads = []triggerWholeRead{
	{table: "key_fills", reason: "a propagation asks which tables are being filled", bound: "one row per table with a key fill"},
	{table: "projects", reason: "deciding what an open viewer or a machine may see reads every project", bound: "one row per project, created by a person"},
	{table: "project_controllers", reason: "an event asks whether a published controller can receive it", bound: "one row per project"},
	{table: "project_privacy_preparations", reason: "the newest preparation of each project decides whether something is private", bound: "one row per change of a project to private, asked by a person"},
	{table: "session_history_complete", reason: "it says from when the history of sessions is whole", bound: "one row"},
	{
		table: "agent_sessions", function: "session_history_complete_check",
		reason: "it looks for a session whose first use has no record", bound: "read once, when an operator says from when the history of sessions is whole",
	},
	{table: "legion_fences", function: "legion_fence_activation", reason: "the refusal of a process names the first fence and counts all", bound: "one row per project"},
	{table: "qualified_need_activation", function: "qualified_need_track_legacy_instance", reason: "it asks whether the rollout is fenced", bound: "one row"},
	{
		table: "embedding_window_membership_owed", function: "embedding_window_membership_guard",
		reason: "the end of the repair of stale block IDs asks for an owner without a reason, and stops at the first", bound: "read once, when that repair ends",
	},
	{table: "search_upkeep_switched", function: "search_upkeep_has_switched", reason: "it asks whether the older search triggers still have work", bound: "one row"},
	{table: "merge_window_repositories", reason: "it asks whether the table holds any row, and stops at the first", bound: "one row per repository with a merge window"},
	{
		table: "comments", function: "message_comments_make",
		reason: "a post of an older server is copied with the posts that it answers, where no comment has them yet",
		bound:  "read when a server of an older release writes a post, when a person deletes a copied post, and in the one copy of the older posts",
	},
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
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	{table: "merge_bot_tree_checks", function: "pull_request_items_row_security_propagate", reason: "no server stores a row in it", bound: "empty"},
=======
>>>>>>> 7d74987e09d8
	{
		table: "issue_external_links", function: "check_states_owe_project_approval_requirement",
		reason: "a project's first or last gated step can change the checks of each of its issues that links a pull request", bound: changedProject,
	},
	{
		table: "delivery_pull_requests", function: "projects_item_claims",
		reason: "a project's new default repository marks the deliveries of the old and the new one that have no head row",
		bound:  "read once when a person changes that setting of a project; in a pod 50,000 deliveries took 0.3 s",
	},
	{
		table: "workflow_task_slots", function: "owe_workflow_task_readiness",
		reason: "a change of a whole repository starts from the issues that hold a task, not from every pull request", bound: "one row per task of an issue's plan",
	},
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======
	{
		table: "comments", function: "message_comments_make",
		reason: "it asks which of the given messages have no comment; the planner reads the whole key only of a small table",
		bound:  "the messages of one statement or of one batch of the copy; in a pod with 1,500 comments it searched comments_pkey for each",
	},
>>>>>>> 7d74987e09d8
	{table: "merge_bot_groups", function: "merge_bot_first_readiness_history", reason: displacedGroup, bound: displacedOnly + groupsStored},
	{table: "merge_bot_groups", function: "merge_bot_repair_first_readiness", reason: displacedGroup, bound: displacedOnly + groupsStored},
	{table: "merge_bot_stagings", function: "merge_bot_first_readiness_history", reason: displacedGroup, bound: displacedOnly + stagingsStored},
	{table: "merge_bot_stagings", function: "merge_bot_repair_first_readiness", reason: displacedGroup, bound: displacedOnly + stagingsStored},
	{table: "event_delivery_publications", function: "event_delivery_truncated", reason: truncated, bound: truncatedRows},
	{table: "event_delivery_queue", function: "event_delivery_truncated", reason: truncated, bound: truncatedRows},
	{table: "event_delivery_state", function: "event_delivery_truncated", reason: truncated, bound: truncatedRows},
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
	displacedGroup = "a batch of a newer judgement displaces others of the merge bot, and the first readiness that they showed is found again, " +
		"by a function that can also read every repository at once"
	displacedOnly  = "read only where a stored first readiness came from a displaced batch; "
	groupsStored   = "a batch older than 30 days is deleted once a later one covers it"
	stagingsStored = "one row per test commit of the merge bot"

	changedProject = "read once when a person changes that setting of a project; in a pod 20,000 links took 0.7 s"

	truncated      = "it follows a truncate, which no server runs"
	truncatedAlone = "only the one after a truncate gives none"
	truncatedRows  = "read once for each truncate"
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

const triggerPlanConnections = 3

func triggerFunctionPlans(t *testing.T) functionplantest.Report {
	t.Helper()
	ctx := t.Context()
	var connections [triggerPlanConnections]*pgx.Conn
	for part := range connections {
		tx, err := Open(t).Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := tx.Rollback(context.Background()); err != nil {
				t.Error(err)
			}
		})
		if _, err := tx.Exec(ctx, triggerSearchedRows); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
			t.Fatal(err)
		}
		connections[part] = ConnOf(tx)
	}
	roots, err := functionplantest.TriggerFunctions(ctx, connections[0])
	if err != nil {
		t.Fatal(err)
	}
	var shares [triggerPlanConnections][]string
	for place, root := range roots {
		shares[place%triggerPlanConnections] = append(shares[place%triggerPlanConnections], root)
	}
	var reports [triggerPlanConnections]functionplantest.Report
	var failures [triggerPlanConnections]error
	var planning sync.WaitGroup
	for part, conn := range connections {
		planning.Go(func() { reports[part], failures[part] = functionplantest.Check(ctx, conn, shares[part]) })
	}
	planning.Wait()
	if err := errors.Join(failures[:]...); err != nil {
		t.Fatal(err)
	}
	whole := functionplantest.Report{Functions: map[string]int{}}
	for _, report := range reports {
		maps.Copy(whole.Functions, report.Functions)
		for _, fault := range report.Faults {
			if !slices.ContainsFunc(whole.Faults, func(held functionplantest.Fault) bool { return held.String() == fault.String() }) {
				whole.Faults = append(whole.Faults, fault)
			}
		}
	}
	return whole
}

func TestEveryTriggerFunctionFindsItsRowsByIndex(t *testing.T) {
	t.Parallel()
	report := triggerFunctionPlans(t)
	t.Logf("planned %d statements in %d functions", report.Statements(), len(report.Functions))
	excused := map[int]bool{}
	for function := range triggerTextsMadeAtRunTime {
		_, planned := report.Functions[function]
		if planned && !slices.ContainsFunc(report.Faults, func(fault functionplantest.Fault) bool {
			return fault.Function == function && errors.Is(fault.Refused, functionplantest.ErrMadeAtRunTime)
		}) {
			t.Errorf("%s makes no text at run time: take it out of triggerTextsMadeAtRunTime", function)
		}
	}
	for _, fault := range report.Faults {
		if errors.Is(fault.Refused, functionplantest.ErrMadeAtRunTime) && triggerTextsMadeAtRunTime[fault.Function] != "" {
			continue
		}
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
