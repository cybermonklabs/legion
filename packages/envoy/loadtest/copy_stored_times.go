package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type copyStoredTime struct {
	Table, Column string
	By            string
	Is            []string
	Paths         []string
	Why           string
}

var copyMovedTimes = []copyStoredTime{
	{Table: "events", Column: "payload", By: "type", Is: asof.IssueStateTypes(), Paths: []string{"closed_at", "updated_at", "claim.at"}, Why: "an issue counts as closed by its close event only where closed_at equals issues.closed_at (workflowstore's verifiedClose and readTaskWorkflowFacts, api/core's canUndoAcceptanceClose); a read as of a time gives the issue all three (asof/shadows_issues.go)"},
	{Table: "events", Column: "payload", By: "type", Is: asof.IssueClaimTypes(), Paths: []string{"claim.at"}, Why: "a read as of a time gives it as issues.claimed_at (asof/shadows_issues.go)"},
	{Table: "events", Column: "payload", By: "type", Is: asof.CommentStateTypes(), Paths: []string{"resolved_at", "edited_at"}, Why: "a read as of a time gives them as the comment's columns (asof/shadows_posts.go)"},
	{Table: "events", Column: "payload", By: "type", Is: asof.MessageStateTypes(), Paths: []string{"edited_at"}, Why: "a read as of a time gives it as messages.edited_at (asof/shadows_posts.go)"},
	{Table: "events", Column: "payload", By: "type", Is: asof.AskStateTypes(), Paths: []string{"edited_at", "asked_of_at", "answer.at", "resolution.at", "approval.approved.at"}, Why: "an answer's event is found by the text of its time (api/workflow_people_asks.go) and is later than an agreement's answer_at or not (api/answer_agreements.go); a read as of a time gives the ask the others (asof/shadows_asks.go)"},
	{Table: "events", Column: "payload", By: "type", Is: []string{"workflow.wait.declared"}, Paths: []string{"deadline"}, Why: "an answer ends the wait only where its event's created_at is at or before the deadline (workflowstore/people_waits.go)"},
	{Table: "asks", Column: "answer", Paths: []string{"at"}, Why: "equals the answer event's time, and answer_agreements.answer_at where a person agreed (api/core's AnswerIsCurrent); the lists of answers take a window of it (sessionanswers)"},
	{Table: "asks", Column: "resolution", Paths: []string{"at"}, Why: "the open asks as of a time and the lists of answers take a window of it (asof/shadows_asks.go, sessionanswers)"},
	{Table: "asks", Column: "approval", Paths: []string{"approved.at"}, Why: "equals artifact_reviews.created_at of the approval that it names (the function asks_normalize_approved_carries_version)"},
	{Table: "graph_tuples", Column: "to_id", By: "kind", Is: []string{graphstore.TupleAnsweredAt}, Paths: []string{""}, Why: "an ask's node holds its answer's time, which equals the time of asks.answer and of the answer's event, by its text too (asks/node_answer.go, graphcensus)"},
	{Table: "graph_tuples", Column: "to_id", By: "kind", Is: []string{graphstore.TupleResolution}, Paths: []string{"at"}, Why: "an ask's node holds its resolution as JSON text, with the time of asks.resolution (asks/node_answer.go)"},
	{Table: "graph_tuples", Column: "to_id", By: "kind", Is: []string{graphstore.AttributeEndsAt}, Paths: []string{""}, Why: "the value of its run's node, which the entry of graph_nodes moves"},
	{Table: "graph_nodes", Column: "attributes", By: "kind", Is: []string{graphstore.KindInteraction}, Paths: []string{graphstore.AttributeEndsAt}, Why: "the end of a run of the command bar, whose node the copy keeps without its row"},
	{Table: "workflow_nodes", Column: "attributes", By: "kind", Is: []string{workflowstore.KindStep}, Paths: []string{workflowstore.AttributeStartedAt, workflowstore.AttributeEndedAt}, Why: "a run's plan is the newest made at or before its start (api/core's planInForce), a result counts as its run's only after the start (api/core/results_ci_attester.go), and the start orders the runs of a task (workflow_step_order, which settleNewerTables writes from it)"},
	{Table: "workflow_tuples", Column: "to_id", By: "kind", Is: []string{workflowstore.AttributeStartedAt, workflowstore.AttributeEndedAt}, Paths: []string{""}, Why: "the values of the run's node, which the entry of workflow_nodes moves"},
	{Table: "workflow_run_launches", Column: "scope_end", Paths: []string{"at"}, Why: "the time that ended_at takes when the launch had none (workflowstore/task_custody.go)"},
	{Table: "workflow_task_carried_heads", Column: "joined_approvals", Paths: []string{"*.approved_at", "*.confirmed_at", "*.ended_at"}, Why: "an approval counts for a merge by its times against pull_request_heads.merged_at and the times of the issue's events (api/gate_joined_landed.go)"},
	{Table: "legion_current", Column: "value", By: "field", Is: []string{legion.FieldWaitingOn}, Paths: []string{"since", "answeredAt"}, Why: "the board gives since beside phase times that move (legion/board_rules.go)"},
	{Table: "legion_observations", Column: "value", By: "field", Is: []string{legion.FieldWaitingOn}, Paths: []string{"since", "answeredAt"}, Why: "the metrics cut a wait at answeredAt among spans of observed_at (legion/metrics/segments.go)"},
	{Table: "pull_request_window_check_first_reads", Column: "records", Paths: []string{"runs.*.*", "statuses.*", "running.*"}, Why: "the server's own clock when it first read each check; it keeps the earlier of two and takes required_check_started_at from them (delivery/window_checks.go)"},
	{Table: "pull_request_window_facts", Column: "github_readiness", Paths: []string{"rules.policy_at", "read_at"}, Why: "readiness is current only where policy_at equals the newest merge_window_readiness_policy_fences.recorded_at and read_at is after github_readiness_invalidated_at (workflowstore/task_pull_evidence.go, delivery/window_github_readiness_repair.go)"},
	{Table: "workflow_task_github_readiness_owed", Column: "basis", Paths: []string{"14", "16"}, Why: "the readiness's policy_at and the newest policy's recorded_at, by their text: the next write of the readiness owes its issue an event where either differs (the function owe_workflow_task_readiness)"},
	{Table: "merge_window_passes", Column: "missing_facts", Paths: []string{"judged_at", "since.*"}, Why: "how long a fact has been missing is counted from since to a later pass (mergewindow/decisions.go)"},
	{Table: "merge_bot_merges", Column: "layers", Paths: []string{"*.landed_at"}, Why: "a day's journal takes a merge by this time or by its columns' (mergebot/mergebotstore/landing.go)"},
	{Table: "merge_bot_merges", Column: "failure_plan", Paths: []string{"attempted_at"}, Why: "a failure check is posted again a set time after it (mergebot/landing.go)"},
}

var copyStayingTimes = []copyStoredTime{
	{Table: "events", Column: "payload", Paths: []string{"due_date"}, Why: "a calendar day, and issues.due_date is one too, which the shift leaves"},
	{Table: "events", Column: "payload", Paths: []string{"created_at", "deleted_at", "previous_claim.at", "rewrite.at", "since", "completed_at", "pass_at", "kept_at", "dropped_at"}, Why: "shown to a reader or sent to a session, and compared with nothing: the server takes these times of a row from its columns"},
	{Table: "events", Column: "payload", By: "type", Is: []string{"ask.answered"}, Paths: []string{"previous_answer.at"}, Why: "the answer that the new one replaced, read for its words and compared with nothing (api/core/events.go, api/core/event_trees.go)"},
	{Table: "events", Column: "payload", By: "type", Is: []string{"step.recorded"}, Paths: []string{"started_at", "ended_at"}, Why: "a run as its write left it, sent to a reader and a session: the server compares the times of the run's node, which move (workflow_nodes)"},
	{Table: "events", Column: "payload", Paths: []string{"reply_block.edited_at", "reply_block.deleted_at"}, Why: "shown beside the reply and compared with nothing: a read takes them from the block that the reply answers (refs.ReplyBlocks)"},
	{Table: "events", Column: "payload", Paths: []string{"versions.*.created_at"}, Why: "shown with a file's versions and compared with nothing: the server takes a version's time from artifact_versions.created_at"},
	{Table: "pull_request_window_checks", Column: "settlement", Paths: []string{"statuses.*.created_at"}, Why: "GitHub's own times of its statuses, which no code compares: the merge window reads the settlement's check runs, by their ids (delivery/window_checks.go)"},
	{Table: "pull_request_window_facts", Column: "github_readiness", Paths: []string{"head_checks.contexts.*.at", "merge_checks.contexts.*.at"}, Why: "GitHub's own times, compared only with others that GitHub gave: it gives the same ones after the copy, so a moved one would hold a newer check for an older one"},
	{Table: "workflow_task_github_readiness_owed", Column: "basis", Paths: []string{"9.contexts.*.at"}, Why: "the readiness's head_checks, which stay"},
	{Table: "pull_request_window_facts", Column: "github_readiness_fence", Paths: []string{"statuses.*.created_at", "change_requests.*.at", "change_requests.*.replacement.at"}, Why: "GitHub's own times of its checks and reviews, compared only with others that GitHub gave (delivery/window_github_readiness_events.go)"},
	{Table: "merge_window_readiness_check_runs", Column: "witness", Paths: []string{"created_at"}, Why: "GitHub's own time of the check run, compared only with a later one of the same check"},
	{Table: "merge_window_readiness_policy_fences", Column: "witness", Paths: []string{"updated_at"}, Why: "GitHub's own time of the ruleset, compared only with a later delivery's (delivery/window_github_readiness_policy.go): a moved one would refuse the next change"},
	{Table: "pull_request_window_facts", Column: "github_readiness", Paths: []string{"rules.read_at"}, Why: "no code reads it"},
	{Table: "legion_current", Column: "value", By: "field", Is: []string{legion.FieldAdmission}, Paths: []string{"rank.readAt", "rank.unread.since"}, Why: "shown to a reader of the board and compared with nothing"},
	{Table: "legion_observations", Column: "value", By: "field", Is: []string{legion.FieldAdmission}, Paths: []string{"rank.readAt", "rank.unread.since"}, Why: "the history of the board's value, compared with nothing"},
	{Table: "legion_event_parts", Column: "events", Paths: []string{"*.changes.*.new.since", "*.changes.*.new.answeredAt", "*.admission.rank.readAt", "*.admission.rank.unread.since"}, Why: "the daemon's messages as they came, held until the last part of their transaction, which the copy never gets; the next whole read deletes them (legion/whole_read.go)"},
	{Table: "workflow_task_imports", Column: "contents", Paths: []string{"attempts.*.started_at", "waits.*.wake_at", "notices.*.owed_at"}, Why: "a request as it came, compared only with the same request sent again; the rows that it wrote hold its times in columns (workflowstore/task_import.go)"},
	{Table: "workflow_task_import_continuations", Column: "contents", Paths: []string{"attempt.started_at"}, Why: "a request as it came, compared only with the same request sent again (workflowstore/task_import.go)"},
	{Table: "spec_check_results", Column: "attestation", Paths: []string{"predicate.recorded_at"}, Why: "a statement given back as it was recorded; the results are ordered by seq (specresults/specresults.go)"},
	{Table: "search_records", Column: "filters", Paths: []string{"since", "until", "as_of"}, Why: "the bounds that a person gave a past search, shown with it"},
}

func copyTimesMoved(table string, c copyColumn, value, shift string) (string, bool) {
	move := "times"
	if c.UDT == "text" {
		move = "timetext"
	}
	arms := ""
	for _, held := range copyMovedTimes {
		if held.Table != table || held.Column != c.Name {
			continue
		}
		moved := fmt.Sprintf("loadtest_copy.%s(%s, array[%s], %s)", move, value, store.QuoteLiterals(held.Paths), shift)
		if held.By == "" {
			return moved, true
		}
		arms += fmt.Sprintf(" when %s in (%s) then %s", quoteIdent(held.By), store.QuoteLiterals(held.Is), moved)
	}
	return "case" + arms + " else " + value + " end", arms != ""
}

const copyTimeFunctionsSQL = `
create function loadtest_copy.moved(t text, secs float8) returns text language sql stable strict as $f$
	select coalesce((select regexp_replace(to_char((((m[1] || m[3])::timestamptz + make_interval(secs => $2)) at time zone 'UTC')
			+ case when m[3] = 'Z' then interval '0' else m[3]::interval end, 'YYYY-MM-DD"T"HH24:MI:SS.US') || m[2], '\.?0+$', '') || m[3]
		from regexp_match($1, '^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?)(\d*)(Z|[+-]\d\d:\d\d)$') m
		where $1 !~ '^0001-01-01T'), $1)
$f$;
create function loadtest_copy.movedat(p jsonb, steps text[], secs float8) returns jsonb language plpgsql stable as $f$
begin
	if cardinality(steps) = 0 then
		return case when jsonb_typeof(p) = 'string' then to_jsonb(loadtest_copy.moved(p #>> '{}', secs)) else p end;
	elsif steps[1] = '*' and jsonb_typeof(p) = 'object' then
		return (select coalesce(jsonb_object_agg(e.key, loadtest_copy.movedat(e.value, steps[2:], secs)), '{}') from jsonb_each(p) e);
	elsif steps[1] = '*' and jsonb_typeof(p) = 'array' then
		return (select coalesce(jsonb_agg(loadtest_copy.movedat(e.value, steps[2:], secs) order by e.o), '[]')
			from jsonb_array_elements(p) with ordinality e(value, o));
	elsif jsonb_typeof(p #> steps[1:1]) <> 'null' then
		return jsonb_set(p, steps[1:1], loadtest_copy.movedat(p #> steps[1:1], steps[2:], secs));
	end if;
	return p;
end
$f$;
create function loadtest_copy.times(p jsonb, paths text[], secs float8) returns jsonb language plpgsql stable as $f$
declare
	path text;
begin
	foreach path in array paths loop
		p := loadtest_copy.movedat(p, string_to_array(path, '.'), secs);
	end loop;
	return p;
end
$f$;
create function loadtest_copy.timetext(v text, paths text[], secs float8) returns text language plpgsql stable as $f$
declare
	path text;
	held text;
begin
	foreach path in array paths loop
		if path = '' then
			v := loadtest_copy.moved(v, secs);
		elsif pg_input_is_valid(v, 'jsonb') then
			held := v::jsonb #>> string_to_array(path, '.');
			v := coalesce(replace(v, to_json(held)::text, to_json(loadtest_copy.moved(held, secs))::text), v);
		end if;
	end loop;
	return v;
end
$f$;
`
