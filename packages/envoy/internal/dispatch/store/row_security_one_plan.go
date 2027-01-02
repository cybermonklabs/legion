//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	planOnceSetting    = "set plan_cache_mode = force_generic_plan"
	searchIndexSetting = "set enable_seqscan = off"
)

// onePlanSettings has a function plan each statement once in a connection. PL/pgSQL plans it anew at each of its first five
// runs otherwise, which costs a save more than the statements themselves.
//
// PostgreSQL keeps the one plan until a table is analyzed. Made on a table of a few rows it would read the whole table, also
// when the table has grown, so the function also searches an index where there is one.
const onePlanSettings = " " + planOnceSetting + " " + searchIndexSetting

// GeneratorMarks says how the newest files render a table's stamp. A registry that renders an older file has them unset.
type GeneratorMarks struct {
	ParentGuard    bool
	onePlan        bool
	primaryKeyRead bool
}

func init() {
	for _, name := range []string{"issue_sessions", "search_coverage_issues"} {
		table := RowSecurityClasses[name]
		table.ParentGuard = true
		RowSecurityClasses[name] = table
	}
	markOnePlan(RowSecurityClasses)
	markPrimaryKeyRead(RowSecurityClasses)
}

// firstOnePlanFunctions is the list of 20261231060000_one_plan alone. A deployed database does not run that file again, so a
// later function stands in onePlanFunctions and not here.
var firstOnePlanFunctions = []string{
	"agent_sessions_row_security_stamp()",
	"answer_agreements_row_security_stamp()",
	"artifact_deletions_row_security_stamp()",
	"artifact_retirements_row_security_stamp()",
	"artifact_reviews_row_security_stamp()",
	"artifact_version_counts_row_security_stamp()",
	"artifact_version_forms_row_security_stamp()",
	"artifact_versions_row_security_stamp()",
	"artifacts_row_security_stamp()",
	"ask_block_state_row_security_stamp()",
	"ask_block_texts_row_security_stamp()",
	"ask_blocks_row_security_stamp()",
	"ask_followers_row_security_stamp()",
	"ask_rewrites_row_security_stamp()",
	"asks_row_security_stamp()",
	"broadcasts_row_security_stamp()",
	"check_result_retractions_row_security_stamp()",
	"check_results_row_security_stamp()",
	"check_state_serials_row_security_stamp()",
	"check_state_sets_row_security_stamp()",
	"check_states_row_security_stamp()",
	"comment_block_state_row_security_stamp()",
	"comment_block_texts_row_security_stamp()",
	"comment_blocks_row_security_stamp()",
	"comment_deliveries_row_security_stamp()",
	"comment_fallback_copies_row_security_stamp()",
	"comment_list_marks_row_security_stamp()",
	"comment_mentions_row_security_stamp()",
	"comment_thread_follows_row_security_stamp()",
	"comment_watermarks_row_security_stamp()",
	"comments_row_security_stamp()",
	"decision_keeps_row_security_stamp()",
	"definitions_row_security_stamp()",
	"delivery_intents_row_security_stamp()",
	"design_gate_changes_row_security_stamp()",
	"design_gate_publications_row_security_stamp()",
	"design_gates_row_security_stamp()",
	"dispatch_recipient_keys(text, boolean)",
	"dispatch_title_writer_keys(jsonb, text, text, boolean, text, text)",
	"dispatch_title_writer_keys(jsonb, text, text, boolean, text, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text, boolean, text, text, text)",
	"dispatch_writer_keys(jsonb, text, text, boolean, text, text, text)",
	"doc_ask_block_authors_row_security_stamp()",
	"doc_checkpoints_row_security_stamp()",
	"doc_closed_edit_sources_row_security_stamp()",
	"doc_conditional_edit_queue_row_security_stamp()",
	"doc_guarded_ranges_row_security_stamp()",
	"doc_pending_authors_row_security_stamp()",
	"doc_refused_clients_row_security_stamp()",
	"doc_retired_clients_row_security_stamp()",
	"doc_room_state_row_security_stamp()",
	"doc_snapshots_row_security_stamp()",
	"doc_updates_row_security_stamp()",
	"document_block_texts_row_security_stamp()",
	"document_block_versions_row_security_stamp()",
	"document_blocks_row_security_stamp()",
	"document_edit_notices_row_security_stamp()",
	"document_indexed_versions_row_security_stamp()",
	"document_search_row_security_stamp()",
	"embedding_issue_sources_row_security_stamp()",
	"embedding_window_states_row_security_stamp()",
	"embeddings_row_security_stamp()",
	"event_write_ids_row_security_stamp()",
	"events_row_security_stamp()",
	"file_text_row_security_stamp()",
	"going_events_row_security_stamp()",
	"going_plan_landings_row_security_stamp()",
	"going_plans_row_security_stamp()",
	"going_request_posts_row_security_stamp()",
	"going_request_sources_row_security_stamp()",
	"going_requests_row_security_stamp()",
	"going_run_events_row_security_stamp()",
	"going_run_steps_row_security_stamp()",
	"going_runs_row_security_stamp()",
	"handoffs_row_security_stamp()",
	"issue_components_row_security_stamp()",
	"issue_external_links_row_security_stamp()",
	"issue_facts_row_security_stamp()",
	"issue_filings_row_security_stamp()",
	"issue_links_row_security_stamp()",
	"issue_role_holder_revisions_row_security_stamp()",
	"issue_role_holders_row_security_stamp()",
	"issue_role_session_holders_row_security_stamp()",
	"issue_sessions_row_security_stamp()",
	"issue_task_progress_rules_row_security_stamp()",
	"issues_never_appended_row_security_stamp()",
	"item_person_mentions_row_security_stamp()",
	"kept_delivery_expiries_row_security_stamp()",
	"message_block_state_row_security_stamp()",
	"message_blocks_row_security_stamp()",
	"message_deliveries_row_security_stamp()",
	"message_send_request_keys_row_security_stamp()",
	"messages_row_security_stamp()",
	"outbox_role_copy_expiries_row_security_stamp()",
	"post_body_history_row_security_stamp()",
	"project_access_changes_row_security_stamp()",
	"push_waits_row_security_stamp()",
	"question_document_revisions_row_security_stamp()",
	"question_owner_revisions_row_security_stamp()",
	"question_version_revisions_row_security_stamp()",
	"reference_excerpt_freshness_row_security_stamp()",
	"reference_excerpt_owed_row_security_stamp()",
	"request_key_steps_row_security_stamp()",
	"request_keys_row_security_stamp()",
	"route_roster_row_security_stamp()",
	"search_coverage_issues_row_security_stamp()",
	"search_items_row_security_stamp()",
	"search_text_versions_row_security_stamp()",
	"session_owners_row_security_stamp()",
	"session_titles_row_security_stamp()",
	"user_agent_pin_row_security_stamp()",
	"user_agent_read_row_security_stamp()",
	"user_agent_reply_read_row_security_stamp()",
	"user_agent_state_row_security_stamp()",
	"user_agent_thread_dismissed_row_security_stamp()",
	"user_ask_snooze_row_security_stamp()",
	"user_document_reads_row_security_stamp()",
	"user_issue_state_row_security_stamp()",
	"user_threads_row_security_stamp()",
	"word_questions_row_security_stamp()",
	"workflow_run_launch_seals_row_security_stamp()",
	"workflow_run_launches_row_security_stamp()",
	"workflow_run_reports_row_security_stamp()",
	"write_suggestions_row_security_stamp()",
}

var droppedKeyFillTables = []string{"answer_agreements", "comment_thread_follows", "decision_keeps"}

var stampsOfDroppedTables = stampsOf(droppedKeyFillTables)

func stampsOf(tables []string) []string {
	stamps := make([]string, 0, len(tables))
	for _, table := range tables {
		stamps = append(stamps, table+"_row_security_stamp()")
	}
	return stamps
}

// onePlanFunctions are all functions with onePlanSettings: those of 20261231060000_one_plan, and each later one, which names them
// in its own text.
//
// Only a function that writes nothing may stand here. A setting of a function also holds for the triggers that its writes
// fire, and a trigger of others would keep a plan made under it.
var onePlanFunctions = slices.Concat(slices.DeleteFunc(slices.Clone(firstOnePlanFunctions), func(function string) bool {
	return slices.Contains(stampsOfDroppedTables, function)
}), []string{"agreements_row_security_stamp()", "check_ins_row_security_stamp()", "check_result_supersessions_row_security_stamp()",
	"comment_acceptances_row_security_stamp()", "comment_send_request_keys_row_security_stamp()", "comments_direct_row_security_stamp()",
	"user_agent_comment_thread_dismissed_row_security_stamp()"})

// tableOfStamp is the table whose rows a stamp gives their keys. A table of which only some rows have a writer has two stamps.
func tableOfStamp(function string) (name string, found bool) {
	name, found = strings.CutSuffix(function, "_row_security_stamp()")
	return strings.TrimSuffix(name, "_"+directStamp), found
}

func stampTables(functions []string) []string {
	var tables []string
	for _, function := range functions {
		if name, found := tableOfStamp(function); found {
			tables = append(tables, name)
		}
	}
	return tables
}

func markOnePlan(classes RowSecurityList) {
	for _, name := range stampTables(onePlanFunctions) {
		table := classes[name]
		table.onePlan = true
		classes[name] = table
	}
}

const olderThanPrimaryKeyRead = "check_result_supersessions"

func markPrimaryKeyRead(classes RowSecurityList) {
	for _, name := range stampTables(onePlanFunctions) {
		table := classes[name]
		table.primaryKeyRead = name != olderThanPrimaryKeyRead
		classes[name] = table
	}
}

func beforePrimaryKeyRead(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	for name, table := range classes {
		table.primaryKeyRead = false
		classes[name] = table
	}
	return classes
}

func (t RowSecurityTable) planSettings() string {
	switch {
	case t.onePlan:
		return onePlanSettings
	case t.GenericPlanStamp:
		return " " + planOnceSetting
	}
	return ""
}

// plannedOnceBefore are the functions whose first file has them plan once already.
var plannedOnceBefore = []string{"comments_row_security_stamp()", "embeddings_row_security_stamp()", "events_row_security_stamp()"}

// droppedWhileServing are the stamps of the two tables that a running server drops once nothing reads them. No migration drops
// them, so a deployed database can lack a stamp that every fresh one has.
var droppedWhileServing = []string{"embedding_issue_sources_row_security_stamp()", "search_coverage_issues_row_security_stamp()"}

const onePlanHead = `-- 20261231060000_one_plan.up.sql: the functions that give a row its keys plan each statement once in a connection.
-- PL/pgSQL plans a statement anew at each of its first five runs, so a connection's first saves pay for it again and again.
-- PostgreSQL keeps the one plan until a table is analyzed. Made on a table of a few rows it would read the whole table, also
-- when the table has grown, so these functions search the index from the start (enable_seqscan).
-- The functions that pass keys on are not here: they write, and the triggers of others would run with these settings.
-- The stamps of going_plan_rows and search_text_versions_spec are not here either. Each looks up a whole key, and another
-- index serves only a part of it. While that part has about one row both cost the same, so the one plan can take that index
-- and keep it when the part has many rows.
-- This changes settings of functions. It changes no function's text and no trigger, and it locks no table.
`

const onePlanDownHead = `-- Takes the settings away. The stamps of comments, embeddings and events had the first one before and keep it.
`

// beforeOnePlan is the registry that renders the files older than 20261231060000_one_plan.
func beforeOnePlan(source RowSecurityList) RowSecurityList {
	classes := beforeUnseenReaders(beforePrimaryKeyRead(source))
	for name, table := range classes {
		table.onePlan = false
		classes[name] = table
	}
	return classes
}

func RowSecurityOnePlanSQL() (string, error) {
	return onePlanHead + onePlanStatements(func(string) string { return onePlanSettings }), nil
}

func RowSecurityOnePlanDownSQL() (string, error) {
	return onePlanDownHead + onePlanStatements(func(function string) string {
		if slices.Contains(plannedOnceBefore, function) {
			return " reset enable_seqscan"
		}
		return " reset plan_cache_mode reset enable_seqscan"
	}), nil
}

func onePlanStatements(change func(function string) string) string {
	var sql strings.Builder
	for _, function := range firstOnePlanFunctions {
		statement := "alter function public." + function + change(function) + ";\n"
		if slices.Contains(droppedWhileServing, function) {
			statement = "do $$ begin\n  if to_regprocedure('public." + function + "') is not null then\n    " + statement + "  end if;\nend $$;\n"
		}
		sql.WriteString(statement)
	}
	return sql.String()
}

const primaryKeyReadHead = `-- A stamp that joins a source by id alone reads it by id in its own statement after the existing conditional FOR KEY SHARE statement.
-- An update that keeps its parent can still read it without locking when the existing guard skips the lock.
-- A stamp that uses its only parent to get the project key can assign that key directly.
-- This migration replaces 72 function definitions and preserves their locks, lock order, trigger definitions, and settings.
`

const primaryKeyReadDownHead = `-- Restores the 72 previous function bodies with plan_cache_mode = force_generic_plan and enable_seqscan = off.
-- This drops no data and changes no trigger. It deletes its version row so the next upgrade applies the migration again.
`

const primaryKeyReadDownTail = "delete from public.schema_migrations where version = 20261231231143;\n"

func RowSecurityPrimaryKeyReadSQL() (string, error) {
	sql, err := primaryKeyReadStatements(false)
	if err != nil {
		return "", err
	}
	return primaryKeyReadHead + sql, nil
}

func RowSecurityPrimaryKeyReadDownSQL() (string, error) {
	sql, err := primaryKeyReadStatements(true)
	if err != nil {
		return "", err
	}
	return primaryKeyReadDownHead + sql + primaryKeyReadDownTail, nil
}

func primaryKeyReadStatements(down bool) (string, error) {
	tables := stampTables(firstOnePlanFunctions)
	classes, installedClasses := beforeUnseenReaders(beforeDirectPosts(RowSecurityClasses)), contentInstalledRegistry()
	for _, name := range tables {
		installed, found := installedClasses[name]
		if !found {
			return "", fmt.Errorf("row security: no installed class for %s", name)
		}
		table := classes[name]
		table.OneArtifactSearch = installed.OneArtifactSearch
		classes[name] = table
	}
	predecessor := beforePrimaryKeyRead(classes)
	const end = "\n$$;\n"
	var sql strings.Builder
	for _, name := range tables {
		before, err := predecessor.stampSQL(name)
		if err != nil {
			return "", err
		}
		after, err := classes.stampSQL(name)
		if err != nil {
			return "", err
		}
		if before == after {
			continue
		}
		if slices.Contains(droppedWhileServing, name+"_row_security_stamp()") {
			return "", fmt.Errorf("row security: cannot replace the stamp of %s because the server can drop its table", name)
		}
		beforeBody, beforeTail, beforeFound := strings.Cut(before, end)
		afterBody, afterTail, afterFound := strings.Cut(after, end)
		if !beforeFound || !afterFound {
			return "", fmt.Errorf("row security: no stamp function body for %s", name)
		}
		if beforeTail != afterTail {
			return "", fmt.Errorf("row security: primary-key read changes the statements after the stamp body for %s", name)
		}
		rendered := afterBody
		if down {
			rendered = beforeBody
		}
		sql.WriteString(rendered + end)
	}
	return sql.String(), nil
}
