package store

import (
	"maps"
	"slices"
	"strings"
)

var searchRecordKeyColumns = []RowSecurityColumn{
	{Name: "filter_project_keys", Type: "text[]"},
	{Name: "filter_projects_truncated", Type: "boolean"},
	{Name: "names_project", Type: "boolean"},
	{Name: "maker_key", Type: "text"},
	{Name: "maker_project_key", Type: "text"},
}

var contentMigrationRegistry RowSecurityList

var contentInstalledRegistry RowSecurityList

var droppedTables = RowSecurityList{
	"search_builtin_ranking": {Class: RowSecurityServer, Holds: "that a boot ranked keyword search with PostgreSQL's built-in text search", Surface: "relationships", Activated: true},
	"word_records_cursor":    {Class: RowSecurityServer, Holds: "the event that a pass reached", Surface: "content", Activated: true},
}

const milestoneRecordType = "milestone.recorded"

var ownerlessEventTypes = []string{
	"access_group.changed", "check_in.reminded", "github_repository.invalidated", "message.accepted", "message.answered",
	"message.created", "message.deleted", "message.delivery", "message.edited", "message.withdrawn", milestoneRecordType, "plan.recorded",
	"priority.updated", "references.published", "step.recorded", "user_agent_state.updated",
}

var recordEventTypes = []string{"step.recorded", "plan.recorded", "check_in.reminded", milestoneRecordType}

func recordParent(types []string) RowSecurityParent {
	return rowOf("issues", "t.type in ("+QuoteLiterals(types)+")"+recordIssueOn)
}

const recordIssueOn = " and p.key = t.payload ->> 'issue'"

func withRecordParent(parents from, types []string) from {
	parents = slices.Clone(parents)
	for index, parent := range parents {
		if parent.Table == "issues" && strings.HasSuffix(parent.On, recordIssueOn) {
			parents[index].On = recordParent(types).On
		}
	}
	return parents
}

var judgedEventTypes = []string{
	"access_group.changed", "architecture.sync_failed", "architecture.synced", "artifact.approved",
	"artifact.changes_requested", "artifact.created", "artifact.human_edited", "artifact.removed", "artifact.renamed",
	"artifact.restored", "artifact.version", "ask.anchor_refreshed", "ask.answered", "ask.asked_of", "ask.edited",
	"ask.follower_added", "ask.follower_removed", "ask.handed_back", "ask.opened", "ask.resolved", "ask.rewrite_failed",
	"ask.rewriting", "block.invalid", "block.repaired", "check.state_changed", "check_in.changed", "check_in.reminded",
	"child.added", "child.removed",
	"child.status", "comment.anchor_refreshed", "comment.answered", "comment.created", "comment.deleted",
	"comment.delivery", "comment.edited", "comment.reopened", "comment.resolved", "controller.feed", "decision.kept",
	"deploy.recorded", "deploy.written", "document.retired", "github_repository.invalidated", "handoff.recorded",
	"issue.claimed", "issue.closed", "issue.created", "issue.deployed", "issue.eligibility_changed",
	"issue.pull_request_attribution_changed", "issue.pull_request_closed", "issue.released", "issue.role_failed",
	"issue.role_holders_changed", "issue.stopped", "issue.updated", "merge_bot.group_recorded",
	"merge_window.stack_lending_changed", "message.accepted", "message.answered", "message.created", "message.deleted",
	"message.delivery", "message.edited", "message.withdrawn", milestoneRecordType, "node.changed", "plan.recorded", "priority.updated",
	"project.access_changed", "project.controller_changed", "project.created", "project.updated",
	"references.published", "result.recorded", "result.retracted", "result.superseded", "role.undelivered",
	"settings.architecture_source.updated", "settings.project_default_assignee.updated",
	"settings.repo_project.updated", "settings.spec_source.updated", "step.recorded", "subscription.remove_requested",
	"subscription.removed", "suggestion.accepted", "suggestion.rejected", "thread.follower_added",
	"thread.follower_removed", "user_agent_state.updated", "user_state.updated", "user_thread_state.updated",
	"workflow.report.accepted", "workflow.task.changed", "workflow.wait.acknowledged", "workflow.wait.declared",
}

var checkInEventTypes = []string{"check_in.changed", "check_in.reminded"}

func beforeCheckIns(classes RowSecurityList, other ...string) RowSecurityList {
	later := append([]string{milestoneRecordType}, checkInEventTypes...)
	return beforeEventTypes(classes, append(later, other...)...)
}

func beforeEventTypes(classes RowSecurityList, kinds ...string) RowSecurityList {
	without := func(types []string) []string {
		return slices.DeleteFunc(slices.Clone(types), func(kind string) bool { return slices.Contains(kinds, kind) })
	}
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(without(judgedEventTypes), without(ownerlessEventTypes))
	events.Parents = withRecordParent(events.Parents, without(recordEventTypes))
	classes["events"] = events
	return classes
}

const checkInTableMigration = "20270101114856_check_ins"

func checkInRowSecuritySQL() (string, error) {
	const name = "check_ins"
	classes := RowSecurityList{name: RowSecurityClasses[name], "issues": RowSecurityClasses["issues"]}
	statements, err := rowSecuritySQL(classes, []string{name})
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicySQL(classes, name)
	if err != nil {
		return "", err
	}
	return statements.Columns[name] + statements.Grants + statements.Stamps + policies, nil
}

const checkInRowSecurityStart = "-- The stored project of a check-in comes from its issue.\n"

const checkInKeyFillDone = `
-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('check_ins', now(), now());
`

const checkInEventsMigration = "20270101114857_events_check_in_judged"

// RowSecurityCheckInEventsSQL renders the stamp that judges both check-in events.
func RowSecurityCheckInEventsSQL() (string, error) {
	const head = "-- " + checkInEventsMigration + ".up.sql: the stamp of events judges check_in.changed and check_in.reminded,\n" +
		"-- so that an event of these types takes the project of its issue: check_in.changed by its issue_key, and\n" +
		"-- check_in.reminded, a record that no issue owns, by the issue that its payload names. The stamp before\n" +
		"-- gave each type that nobody judged to the readers of every project.\n" +
		"--\n" +
		"-- Locks: none on a table. The function reads the same columns as before, so the triggers that the\n" +
		"-- content stages made stay as they are.\n"
	return eventsStampSQL(head, beforeEventTypes(cloneRowSecurityClasses(RowSecurityClasses), milestoneRecordType))
}

// RowSecurityCheckInEventsDownSQL restores the stamp installed by the role-failure migration.
func RowSecurityCheckInEventsDownSQL() (string, error) {
	const head = "-- Restores events_row_security_stamp as 20261231093547 made it, including issue.role_failed.\n" +
		"-- Run it only once no process serves a build that writes check-in events.\n"
	return eventsStampSQL(head, beforeCheckIns(cloneRowSecurityClasses(RowSecurityClasses)))
}

const milestoneEventsMigration = "20270101120724_events_milestone_judged"

// RowSecurityMilestoneEventsSQL renders the stamp that takes the project of a milestone record from the issue it names.
func RowSecurityMilestoneEventsSQL() (string, error) {
	const head = "-- " + milestoneEventsMigration + ".up.sql: a milestone record takes the project of the issue in its payload.\n" +
		"-- This replaces the stamp function and takes no locks on tables.\n"
	return eventsStampSQL(head, RowSecurityClasses)
}

// RowSecurityMilestoneEventsDownSQL restores the stamp installed by the check-in migration.
func RowSecurityMilestoneEventsDownSQL() (string, error) {
	const head = "-- Restores events_row_security_stamp as " + checkInEventsMigration + ".up.sql made it.\n" +
		"-- Run it only once no process serves a build that writes milestone.recorded.\n"
	return eventsStampSQL(head, beforeEventTypes(cloneRowSecurityClasses(RowSecurityClasses), milestoneRecordType))
}

var contentRelations = []string{
	"agent_sessions", "answer_agreements", "architecture_snapshots", "architecture_sources",
	"artifact_deletions", "artifact_retirements", "artifact_reviews", "artifact_version_counts",
	"artifact_version_forms", "artifact_versions", "artifacts", "ask_block_state", "ask_block_texts",
	"ask_blocks", "ask_followers", "ask_rewrites", "asks", "broadcasts", "check_result_retractions",
	"check_result_supersessions", "check_results", "check_state_serials", "check_state_sets", "check_states", "comment_block_state",
	"comment_block_texts", "comment_blocks", "comment_deliveries", "comment_fallback_copies",
	"comment_list_marks", "comment_mentions", "comment_thread_follows", "comment_watermarks", "comments",
	"component_depends", "component_facts", "components", "decision_keeps", "definitions", "delivery_intents",
	"doc_ask_block_authors", "doc_checkpoints", "doc_closed_edit_sources", "doc_conditional_edit_queue",
	"doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients", "doc_retired_clients", documentRoomState, "doc_snapshots",
	"doc_updates", "document_block_texts", "document_block_versions", "document_blocks", "document_edit_notices",
	"document_indexed_versions", "document_search", "embedding_issue_sources", "embedding_window_states",
	"embeddings", "event_write_ids", "events", "file_text", "going_events", "going_plan_landings", "going_plan_rows", "going_plans",
	"going_request_posts", "going_request_sources", "going_requests", "going_run_events", "going_run_steps", "going_runs", "handoffs",
	"issue_component_members", "issue_components", "issue_external_links", "issue_facts", "issue_filings",
	"issue_links", roleHolderRevisions, "issue_role_holders", "issue_role_session_holders", "issue_task_progress_rules",
	"item_person_mentions", "kept_delivery_expiries",
	"meaning_vectors", "meaning_vectors_default", "message_block_state", "message_blocks", "message_deliveries",
	"message_send_request_keys", "messages", "outbox_role_copy_expiries", "post_body_history",
	"question_document_revisions", "question_owner_revisions", "question_project_revisions", "question_version_revisions",
	"reference_excerpt_freshness", "reference_excerpt_owed", "route_roster", "search_coverage_issues",
	"search_opened_hits", "search_records", "search_term_queue", "search_term_stats", "search_term_totals",
	"search_text_versions", "search_text_versions_spec", "session_owners", "session_titles", "spec_check_results",
	"spec_check_run_reads", "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_state",
	"user_agent_thread_dismissed", "user_ask_snooze", "user_document_reads", "word_questions", "write_suggestions",
	"block_grammar_owed", "check_state_pull_scope_owed", "check_states_owed", "doc_compaction_owed", "doc_settlements_pending",
	"going_run_grants", "key_fills", "meaning_vectors_fill", "meaning_vectors_owner_repairs",
	"artifact_version_pass_owed", "artifact_version_pass_sweep", "dpop_proofs", "podview_metric_cache", "podview_metric_refreshes", "reference_excerpt_backoff", "search_coverage_counts", "search_coverage_deltas",
	"github_read_claims", "github_reader_proofs", "github_repository_generations", "github_repository_visibility",
	"github_snippet_files", "github_snippet_refs", "server_process_session_recording",
	"embedding_queue", "search_upkeep_counts", "search_upkeep_enqueues", "search_upkeep_issues", "search_upkeep_mark_texts",
	"search_upkeep_marks", "search_upkeep_state", "search_upkeep_window_ages",
	"search_items", "search_items_bm25_terms", "search_items_bm25_terms_fill",
	"search_items_queue", "search_items_unwritten", "server_process_excerpts_owed_by_document",
	"user_threads", "push_waits", "push_deliveries", "push_subscriptions", "request_keys", "request_key_steps",
	"projects", "project_access", "project_access_changes", "project_controllers", "project_privacy_acks",
	"project_privacy_preparations", "project_rank_orders", "project_role_holder_marks",
	"legion_current", "legion_event_cursors", "legion_event_parts", "legion_fences", "legion_observations", "legion_reads", "legion_settings",
	"design_gate_changes", "design_gate_publications", "design_gates", "core_outage_effects", "core_outage_items",
	"user_issue_state",
	"issue_sessions", "spec_sources", "near_copy_checks", "related_checks",
	"session_moves", "text_tree_rebuild", "text_trees", "text_trees_legacy",
	"writing_check_events",
	"session_projects", "session_reached_projects", "route_roster_session_projects",
}

func searchItemParents() from {
	return from{
		rowOf("issues", "t.kind = 'issue' and p.key = t.id"),
		rowOf("artifacts", "t.kind = 'document' and p.id::text = t.id"),
		rowOf("comments", "t.kind = 'comment' and p.id::text = t.id"),
		rowOf("asks", "t.kind = 'ask' and p.id::text = t.id"),
		rowOf("messages", "t.kind = 'message' and p.id::text = t.id"),
	}
}

func claimantOf() from {
	return from{
		rowOf("agent_sessions", "t.kind = 'session' and p.id = t.item_id"),
		rowOf("projects", "t.kind = 'project' and p.key = t.item_id"),
	}
}

const unnamedHolderStep = `if new.kind = 'issue' and (was_unfilled or copy_replacing or copy_pending) and new.target_project_keys is not null
  and (exists (select from public.issues held where held.key = new.item_id and held.claimed_by ->> 'kind' = 'session')
    or tg_op = 'UPDATE' and not copy_replacing and old.target_project_keys is null and old.copied_project_keys is not null)
  and not exists (select from public.going_request_sources agent where agent.request_id = new.request_id and agent.kind = 'session') then
  new.target_project_keys := null;
end if;
`

const unnamedHolderWaits = `t.kind = 'issue' and t.target_project_keys is null and t.copied_project_keys is not null
  and (t.project_key is not null or t.owner is not null)
  and not exists (select from public.going_request_sources agent where agent.request_id = t.request_id and agent.kind = 'session')`

// GoingRunShapeWithSources is the first shape of a stored run (goingrun.Shape) whose run row names the projects of
// everything that the run has read, before the run stores what it made from it. Nothing says where the steps, frames and
// plans of an earlier shape come from, so their keys stay unfinished. No server works on a run of a later shape than its
// own, so none adds such rows to a run of this shape.
const GoingRunShapeWithSources = 2

var goingRunRecords = []string{"going_run_steps", "going_run_events", "going_plans"}

func init() {
	for _, name := range contentRelations {
		table := RowSecurityClasses[name]
		table.Unkeyed, table.Surface, table.Activated = false, "content", true
		RowSecurityClasses[name] = table
	}
	for _, name := range []string{"message_block_state", "message_blocks", "message_send_request_keys", "item_person_mentions", "kept_delivery_expiries", "post_body_history", "outbox_role_copy_expiries", "user_agent_thread_dismissed"} {
		table := RowSecurityClasses[name]
		table.Class, table.EachTarget = RowSecurityLink, true
		table.giveTargets(name, secondProjectsOf(table.Parents))
		RowSecurityClasses[name] = table
	}
	for _, name := range []string{"decision_keeps", "user_document_reads"} {
		table := RowSecurityClasses[name]
		person := "t.kept_by"
		if name == "user_document_reads" {
			person = "t.login"
		}
		table.WriterActor = "jsonb_build_object('kind', 'user', 'id', " + person + ")"
		RowSecurityClasses[name] = table
	}
	messages := RowSecurityClasses["messages"]
	messages.EveryProjectWhen, messages.EveryProjectReader = undeliveredNotice, true
	messages.Changes = append(messages.Changes, rowOf("messages", "p.in_reply_to = t.id and p.project_key is null"))
	RowSecurityClasses["messages"] = messages
	for _, name := range slices.Sorted(maps.Keys(errorReceipts)) {
		table := RowSecurityClasses[name]
		table.EveryProjectReader = true
		RowSecurityClasses[name] = table
	}
	for _, name := range []string{"user_agent_state", "user_agent_read", "user_agent_pin", "user_agent_reply_read"} {
		table := RowSecurityClasses[name]
		table.Parents, table.Owner = nil, "'person:' || t.login"
		RowSecurityClasses[name] = table
	}
	threads := RowSecurityClasses["user_threads"]
	threads.Class, threads.Key, threads.Owner = RowSecurityLink, "subject_project", "'person:' || t.login"
	threads.Parents = from{
		rowOf("asks", "t.kind = 'ask' and p.id = t.thread_id"),
		rowOf("comments", "t.kind = 'comment' and p.id = t.thread_id"),
		rowOf("messages", "t.kind = 'message' and p.id = t.thread_id"),
		rowOf("projects", "p.key = t.project_key"),
	}
	threads.Unfound = "its project places it where its item is gone"
	threads.Targets, threads.EachTarget = secondProjectsOf(from{rowOf("messages", "t.kind = 'message' and p.id = t.thread_id")}), true
	RowSecurityClasses["user_threads"] = threads
	for name, columns := range map[string][]string{
		"messages":           {"in_reply_to", "replies_to_quote", "replies_to_block"},
		"comment_deliveries": {"comment_id"},
		"message_deliveries": {"message_id"},
		"delivery_intents":   {"post_kind", "post_id"},
	} {
		table := RowSecurityClasses[name]
		table.CopyChanges = columns
		RowSecurityClasses[name] = table
	}
	runs := RowSecurityClasses["going_runs"]
	page := rowOf("projects", "p.key = t.context ->> 'project' and "+visibleToWriter("p.key"))
	runs.Parents = from{rowOf("issues", "p.key = t.context ->> 'issue' and "+visibleToWriter("p.project_key")), page}
	runs.Targets = append(runs.Targets, copiedRowOf(page))
	RowSecurityClasses["going_runs"] = runs
	requests := RowSecurityClasses["going_requests"]
	requests.Parents = from{rowOf("projects", "p.key = t.project and "+visibleToWriter("p.key"))}
	RowSecurityClasses["going_requests"] = requests
	runEvents := RowSecurityClasses["going_run_events"]
	plan := rowOf("going_plans", "t.name = 'plan' and p.run_id = t.run_id and p.plan::text = t.data ->> 'plan'")
	runEvents.Targets = append(runEvents.Targets, copiedRowOf(plan), copiedRowOf(secondProjectOf(plan)))
	RowSecurityClasses["going_run_events"] = runEvents
	replay := RowSecurityClasses["request_keys"]
	replay.Source, replay.Key, replay.EachTarget, replay.Owner = true, "subject_project", true, deploymentOwned
	replay.Unfound = "once anything is private, the server repeats a kept answer only after it finds the item that the answer names"
	for _, name := range []string{"going_request_sources", "going_events"} {
		table := RowSecurityClasses[name]
		if name == "going_request_sources" {
			table.CopyChanges = []string{"kind", "item_id"}
		} else {
			table.CopyChanges = []string{"name", "data -> 'kind'", "data -> 'id'"}
		}
		for _, parent := range searchItemParents() {
			if name == "going_request_sources" {
				parent.On = strings.ReplaceAll(parent.On, "t.id", "t.item_id")
			} else {
				parent.On = "t.name = 'item' and " + strings.ReplaceAll(strings.ReplaceAll(parent.On,
					"t.kind", "(t.data ->> 'kind')"), "t.id", "(t.data ->> 'id')")
			}
			table.Targets = append(table.Targets, parent, secondProjectOf(parent),
				copiedRowOf(parent), copiedRowOf(secondProjectOf(parent)))
		}
		if name == "going_request_sources" {
			table.Targets = append(append(table.Targets, claimantOf()...), copiedRowsOf(claimantOf())...)
		}
		RowSecurityClasses[name] = table
	}
	posts := RowSecurityClasses["going_request_posts"]
	posts.CopyChanges = []string{"comment_id", "message_id"}
	for _, parent := range slices.Clone(posts.Targets) {
		parent.Copy = false
		posts.Targets = append(posts.Targets, parent)
	}
	RowSecurityClasses["going_request_posts"] = posts
	replay.Parents = copiedRowsOf(from{
		rowOf("messages", "p.id::text = t.recovery ->> 'message_id'"),
		rowOf("comments", "p.id::text = t.recovery ->> 'comment_id'"),
		rowOf("broadcasts", uuidNamed("id", "t.recovery ->> 'broadcast_id'")),
		rowOf("artifact_versions", uuidNamed("artifact_id", "t.recovery ->> 'artifact_id'")+" and "+numberNamed("number", "t.recovery ->> 'version'")),
		rowOf("artifacts", "p.id::text = t.recovery ->> 'artifact_id'"),
		rowOf("definitions", uuidNamed("id", "t.recovery ->> 'definition_id'")),
		rowOf("workflow_run_reports", uuidNamed("id", "t.recovery ->> 'receipt'")),
		rowOf("issues", "p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue' or "+
			"p.key = t.recovery -> 'answer' -> 'issue' ->> 'key' or p.key = t.recovery ->> 'admission_issue'"),
		rowOf("projects", "p.key = t.recovery -> 'answer' ->> 'project'"),
	})
	identities := map[string]string{
		"messages":       "p.id::text = t.source_id",
		"comments":       "p.id::text = t.source_id",
		"asks":           "p.id::text = t.source_id",
		"broadcasts":     uuidNamed("id", "t.source_id"),
		"artifacts":      "p.id::text = t.source_id",
		"definitions":    uuidNamed("id", "t.source_id"),
		"issues":         "p.key = t.source_id",
		"projects":       "p.key = t.source_id",
		"check_results":  "p.id::text = t.source_id",
		"handoffs":       uuidNamed("id", "t.source_id"),
		"going_requests": uuidNamed("id", "t.source_id"),
		"going_runs":     uuidNamed("id", "t.source_id"),
	}
	for _, relation := range slices.Sorted(maps.Keys(identities)) {
		replay.Parents = append(replay.Parents, copiedRowOf(rowOf(relation, "t.source_relation = '"+relation+"' and "+identities[relation])))
	}
	changed := rowOf("issues", `p.key = any(array(select entry ->> 'key' from jsonb_array_elements(case when jsonb_typeof(t.recovery -> 'answer' -> 'changed') = 'array' then t.recovery -> 'answer' -> 'changed' else '[]'::jsonb end) entry))`)
	replay.giveTargets("request_keys", append(copiedRowsOf(append(secondProjectsOf(replay.Parents), changed)),
		secondProjectOf(rowOf("request_key_steps", "p.login = t.login and p.idempotency_key = t.idempotency_key"))))
	RowSecurityClasses["request_keys"] = replay
	heads := RowSecurityClasses["pull_request_heads"]
	heads.JudgedTriggers = map[string]string{
		"pull_request_heads_older_read":   "it skips an update of an older read order, and otherwise returns the row as it is",
		"pull_request_heads_unread_write": "it takes the read mark away only where a fact changes, and otherwise returns the row as it is",
	}
	RowSecurityClasses["pull_request_heads"] = heads
	steps := RowSecurityClasses["request_key_steps"]
	steps.Source, steps.EachTarget = true, true
	steps.Parents = copiedRowsOf(from{rowOf("issues", "p.key = t.entry ->> 'key'")})
	steps.giveTargets("request_key_steps", steps.Parents)
	steps.Changes = from{rowOf("request_keys", "p.login = t.login and p.idempotency_key = t.idempotency_key")}
	RowSecurityClasses["request_key_steps"] = steps
	event := RowSecurityClasses["events"]
	event.WriterActor, event.EachTarget = "t.actor", true
	comment := rowOf("comments", "t.type like 'comment.%' and p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')")
	message := rowOf("messages", "t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')")
	event.Parents = append(copiedRowsOf(from{comment, message}), event.Parents...)
	ask := rowOf("asks", "t.type like 'ask.%' and p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')")
	event.Parents = append(copiedRowsOf(from{ask}), event.Parents...)
	event.Targets = append(event.Targets, rowOf("agent_sessions", "t.type = 'user_agent_state.updated' and p.id = (t.payload ->> 'session_id')"))
	event.Targets = append(event.Targets, rowOf("issues", "t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.issue_key"))
	later := rowOf("check_results", "t.type = 'result.superseded' and "+uuidNamed("id", "t.payload ->> 'result_id'"))
	earlier := rowOf("check_results", "t.type = 'result.superseded' and "+uuidNamed("id", "t.payload ->> 'supersedes'"))
	event.Targets = append(event.Targets, copiedRowsOf(from{
		later, secondProjectOf(later), earlier, secondProjectOf(earlier),
		rowOf("issues", "t.type in ('result.recorded', 'result.retracted') and p.key = t.payload ->> 'issue'"),
		secondProjectOf(message),
		secondProjectOf(rowOf("message_deliveries", "t.type = 'message.delivery' and "+uuidNamed("message_id", "t.payload ->> 'message_id'")+" and p.attempt::text = t.payload ->> 'attempt'")),
		secondProjectOf(rowOf("comment_deliveries", "t.type = 'comment.delivery' and "+uuidNamed("comment_id", "t.payload ->> 'comment_id'")+" and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target'")),
	})...)
	event.EveryProjectWhen = eventsOfEveryProject(judgedEventTypes, ownerlessEventTypes)
	event.EveryProjectReader = true
	RowSecurityClasses["events"] = event
	contentMigrationRegistry = beforeLeftToFill(beforeNodeChanged(beforeJoinedStage(beforeIssueNames(RowSecurityClasses))))
	delete(contentMigrationRegistry, "check_ins")
	maps.Copy(contentMigrationRegistry, droppedTables)
	contentMigrationRegistry[documentRoomState] = RowSecurityTable{Class: RowSecurityOpen}
	contentMigrationRegistry["check_result_supersessions"] = RowSecurityTable{Class: RowSecurityOpen}
	contentMigrationRegistry[roleHolderRevisions] = RowSecurityTable{Class: RowSecurityOpen}
	documentRevisionSources(RowSecurityClasses)
	for _, name := range []string{"issue_sessions", "search_coverage_issues"} {
		table := RowSecurityClasses[name]
		table.ParentGuard = true
		RowSecurityClasses[name] = table
	}
	contentInstalledRegistry = beforeLeftToFill(beforeNodeChanged(beforeJoinedStage(RowSecurityClasses)))
	maps.Copy(contentInstalledRegistry, droppedTables)
	markOnePlan(RowSecurityClasses, true)
	addressed := RowSecurityClasses["messages"]
	addressed.reachesUnseen = true
	RowSecurityClasses["messages"] = addressed
	markPrimaryKeyRead(RowSecurityClasses)
}

func beforeJoinedStage(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	components, versions, suggestions := classes["components"], classes["artifact_versions"], classes["write_suggestions"]
	components.FixedKeys, components.StoredAgain, suggestions.OneArtifactSearch = "", false, true
	classes["components"], classes["artifact_versions"], classes["write_suggestions"] = components, versions, suggestions
	for name, table := range classes {
		for _, edges := range []from{table.Parents, table.Targets} {
			for index := range edges {
				if edges[index].Table == "issues" && edges[index].Required != "" {
					edges[index].Late = false
				}
			}
		}
		classes[name] = table
	}
	return classes
}

func contentSQLTables() []string {
	names := slices.Clone(contentRelations)
	for name, table := range droppedTables {
		if table.Surface == "content" {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return len(RowSecurityClasses[name].CustomKeyColumns) != 0
	})
}

// RowSecurityRelations lists the canonical relations owned by a work surface.
func RowSecurityRelations(surface string) []string {
	var names []string
	for name, table := range RowSecurityClasses {
		if table.Surface == surface {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

var rowSecurityInitialActivation = func() map[string]bool {
	initial := make(map[string]bool, len(RowSecurityClasses))
	for name, table := range RowSecurityClasses {
		initial[name] = table.Unkeyed
	}
	return initial
}()

// RegisterRowSecuritySurface activates the relations annotated with surface after its migration is included.
func RegisterRowSecuritySurface(classes RowSecurityList, surface string) {
	for name, table := range classes {
		if table.Surface == surface {
			table.Unkeyed, table.Activated = table.TargetOnly, true
			classes[name] = table
		}
	}
}

// RowSecuritySurfaceActive reports whether a migration registered the surface's stored-row contract.
func RowSecuritySurfaceActive(surface string) bool {
	for _, table := range RowSecurityClasses {
		if table.Surface == surface && table.Activated {
			return true
		}
	}
	return false
}

func contentOnlyRegistry(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range classes {
		surface := RowSecurityClasses[name].Surface
		if surface != "" && surface != "content" {
			table.Activated, table.TargetOnly = false, false
			if initial, ok := rowSecurityInitialActivation[name]; ok {
				table.Unkeyed = initial
			} else {
				table.Unkeyed = true
			}
			classes[name] = table
		}
	}
	return classes
}

func contentSQLRegistry() RowSecurityList {
	return contentOnlyRegistry(contentMigrationRegistry)
}

func contentFinalRegistry() RowSecurityList {
	return contentOnlyRegistry(contentInstalledRegistry)
}

func activePropagationTables(classes RowSecurityList) []string {
	var active []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			active = append(active, name)
		}
	}
	return active
}

func cloneRowSecurityClasses(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	for name, table := range classes {
		table.Parents = slices.Clone(table.Parents)
		table.Targets = slices.Clone(table.Targets)
		table.Changes = slices.Clone(table.Changes)
		table.CustomKeyColumns = slices.Clone(table.CustomKeyColumns)
		table.CopyChanges = slices.Clone(table.CopyChanges)
		table.KeyOrder = slices.Clone(table.KeyOrder)
		classes[name] = table
	}
	return classes
}

func visibleToWriter(column string) string {
	return "(" + viewerAbsent + " or " + column + " = any((select public.dispatch_viewer_projects())::text[]))"
}

func goingEvidenceSourcePresent(classes RowSecurityList, name string, read *stampSourceCache) string {
	var sources []string
	for _, parent := range classes[name].Targets {
		claimant := name == "going_request_sources" && (parent.Table == "agent_sessions" || parent.Table == "projects")
		if !parent.Copy || parent.Second || !claimant && !slices.Contains(itemTables, parent.Table) {
			continue
		}
		placed := ""
		if parent.Table == "agent_sessions" {
			placed = "p.project_key is not null"
		}
		exists := "exists (select from public." + parent.Table + " p where " + parent.On + ")"
		if placed != "" {
			exists = "exists (select from public." + parent.Table + " p where (" + parent.On + ") and " + placed + ")"
		}
		if read != nil {
			exists = read.exists(parent, placed)
		}
		sources = append(sources, exists)
	}
	present := "(" + strings.Join(sources, " or ") + ")"
	if name == "going_events" {
		present = "t.name <> 'item' or " + present
	}
	return present
}
