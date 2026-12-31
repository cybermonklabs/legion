package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	copyEmptyReaders = []string{"target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties"}
	copyEmptyWriter  = []string{"writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project"}
)

// copyEmptyColumns are the columns that hold what the server's row security needs to know of a row. Its
// triggers compute most of them from the rows that the row names, and a server fills them again on
// what it writes to the copy. One can hold a private project's key or a person's login, so the scrub
// empties them (emptyStoredKeys), and no rule of a table names one. Where the copy's record says
// stored_keys carry, the multiply fills them again (fillStoredKeys). In a table without such a trigger
// no server writes them yet, so there the copy stops at a value (copyFilledColumns).
var copyEmptyColumns = []struct{ columns, tables []string }{
	{[]string{"project_key"}, []string{
		"answer_agreements", "ask_block_state", "ask_block_texts", "ask_blocks", "ask_followers", "ask_rewrites", "asks", "check_state_serials",
		"comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_list_marks", "comment_mentions",
		"comment_thread_follows", "comment_watermarks", "comments", "design_gate_changes", "design_gate_publications", "design_gates",
		"embedding_issue_sources", "event_write_ids", "handoffs", "issue_components", "issue_external_links", "issue_resolved",
		"issue_role_holder_revisions", "issue_role_holders", "issue_role_session_holders", "issue_sessions", "issue_task_progress_rules", "issues_never_appended",
		"project_access_changes", "push_waits", "search_coverage_issues", "search_text_versions_spec", "user_ask_snooze", "user_issue_state",
		"workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports",
	}},
	{slices.Concat(copyEmptyReaders, []string{"source_rule_required", "words_unread"}), []string{
		"branch_commits", "ci_check_map_heads", "ci_check_maps", "ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_merged_head_runs",
		"ci_workflow_jobs", "ci_workflow_runs", "commit_holds", "commit_pull_reads", "delivery_changes", "delivery_run_jobs",
		"delivery_run_warnings", "delivery_runs", "deploys", "merge_bot_merges", "merge_bot_outcomes", "merge_bot_pull_request_claims",
		"merge_bot_run_causes", "merge_bot_staging_cancels", "merge_bot_staging_pushes", "merge_bot_stagings", "merge_bot_tells",
		"merge_bot_tree_checks", "merge_window_code_owners", "merge_window_events", "merge_window_label_writes", "merge_window_merge_groups",
		"merge_window_repositories", "merge_window_stack_lending", "pull_request_attribution_moves", "pull_request_event_window_checks",
		"pull_request_former_heads", "pull_request_reads_owed", "pull_request_reviews", "pull_request_window_checks", "pull_request_window_facts",
		"pull_request_window_files",
	}},
	{[]string{"project_key", "owner", "parties"}, []string{
		"artifact_retirements", "artifact_version_counts", "artifact_version_forms", "doc_ask_block_authors", "doc_checkpoints",
		"doc_closed_edit_sources", "doc_conditional_edit_queue", "doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients",
		"doc_retired_clients", "doc_snapshots", "doc_updates", "document_block_texts", "document_block_versions", "document_blocks",
		"document_edit_notices", "document_indexed_versions", "document_search", "file_text", "priority_nodes", "question_document_revisions",
		"question_owner_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed", "route_roster",
		"session_owners", "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_state",
	}},
	{slices.Concat(copyEmptyReaders, []string{"project_key", "owner", "parties"}), []string{
		"block_refs", "embedding_window_states", "going_events", "going_plan_landings", "going_plan_rows", "going_plans", "going_request_posts",
		"going_request_sources", "going_run_events", "going_run_steps", "graph_tuples", "item_person_mentions", "kept_delivery_expiries",
		"message_block_refs", "message_block_state", "message_blocks", "message_send_request_keys", "outbox_role_copy_expiries",
		"post_body_history", "priority_tuples", "refs", "request_key_steps", "user_agent_thread_dismissed", "workflow_tuples",
	}},
	{slices.Concat(copyEmptyWriter, []string{"project_key", "owner", "parties"}), []string{
		"artifact_reviews", "artifact_versions", "decision_keeps", "user_document_reads", "workflow_nodes",
	}},
	{slices.Concat(copyEmptyReaders, []string{"project_key"}), []string{"ask_block_refs", "check_result_retractions", "check_results", "comment_block_refs"}},
	{slices.Concat(copyEmptyReaders, []string{"subject_project", "owner", "parties"}), []string{"embeddings", "search_items", "user_threads", "word_questions"}},
	{slices.Concat(copyEmptyReaders, copyEmptyWriter, []string{"project_key", "owner", "parties"}), []string{"broadcasts", "going_requests", "going_runs"}},
	{[]string{"project_key", "target_project_key", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties"}, []string{"check_state_sets", "check_states", "issue_links"}},
	{slices.Concat(copyEmptyWriter, []string{"subject_project", "owner", "parties"}), []string{"artifacts"}},
	{slices.Concat(copyEmptyReaders, copyEmptyWriter, []string{"subject_project", "owner", "parties"}), []string{"definitions"}},
	{copyEmptyReaders, []string{"issue_facts", "issue_filings"}},
	{[]string{"id", "project_key", "placed_by_broker", "person", "target_project_keys", "used_without_list_by", "first_at", "owner", "parties", "seen_before"}, []string{"agent_sessions"}},
	{[]string{"subject_project", "owner", "parties"}, []string{"artifact_deletions"}},
	{slices.Concat(copyEmptyReaders, []string{"project_key", "error_author"}), []string{"comment_deliveries"}},
	{slices.Concat(copyEmptyReaders, []string{"project_key", "owner", "parties", "writer_projects"}), []string{"delivery_intents"}},
	{slices.Concat(copyEmptyReaders, []string{"deploy_id", "deploy_merge_sha", "deploy_attributed_at", "source_rule_required", "words_unread", "item_claim_issue_keys", "item_claims_unread", "item_own_claimed", "item_words_unread"}), []string{"delivery_pull_requests"}},
	{slices.Concat(copyEmptyReaders, copyEmptyWriter, []string{"subject_project", "owner", "parties", "source_rule_required", "words_unread"}), []string{"events"}},
	{slices.Concat(copyEmptyReaders, []string{"subject_project", "owner", "subject_parties"}), []string{"graph_nodes"}},
	{[]string{"project_key", "owner_key", "parties"}, []string{"doc_room_state"}},
	{[]string{"filter_project_keys", "filter_projects_truncated", "names_project", "maker_key", "maker_project_key"}, []string{"search_opened_hits", "search_records"}},
	{[]string{"projects"}, []string{"legion_reads"}},
	{[]string{"entries"}, []string{"merge_bot_queue_reads"}},
	{slices.Concat(copyEmptyReaders, []string{"source_rule_required", "words_unread", "named_pull_requests"}), []string{"merge_bot_staging_left"}},
	{slices.Concat(copyEmptyReaders, []string{"project_key", "owner", "parties", "error_author"}), []string{"message_deliveries"}},
	{slices.Concat(copyEmptyReaders, copyEmptyWriter, []string{"project_key", "owner", "parties", "recipient_person", "recipient_decided"}), []string{"messages"}},
	{slices.Concat(copyEmptyReaders, []string{"source_rule_required", "words_unread", "item_claim_issue_keys", "item_claims_unread", "item_own_claimed", "item_words_unread"}), []string{"pull_request_heads"}},
	{slices.Concat(copyEmptyReaders, []string{"subject_project", "owner", "parties", "source_relation", "source_id"}), []string{"request_keys"}},
	{slices.Concat(copyEmptyReaders, []string{"subject_project"}), []string{"search_text_versions"}},
	{slices.Concat(copyEmptyWriter, []string{"project_key", "owner", "parties", "writer_actor"}), []string{"session_titles"}},
	{slices.Concat(copyEmptyReaders, []string{"project_key", "owner", "parties", "suggested_project_key"}), []string{"write_suggestions"}},
}

func copyEmptyOf(table string) []string {
	for _, empty := range copyEmptyColumns {
		if slices.Contains(empty.tables, table) {
			return empty.columns
		}
	}
	return nil
}

// copyKeyTriggers holds for a trigger t that only fills columns of copyEmptyColumns.
const copyKeyTriggers = `(t.tgname like 'zz\_row\_security\_%' or t.tgname in ('session_titles_writer_source',
	'dispatch_stamp_search_record', 'dispatch_stamp_search_opened_hit', 'dispatch_search_record_changes'))`

// copyKeyTriggersSQL lists the key triggers. One that runs before the write fills columns of its own table.
const copyKeyTriggersSQL = `select c.relname::text as table_name, t.tgname::text as name, t.tgenabled::text as enabled, t.tgtype & 2 <> 0 as fills
	from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and ` + copyKeyTriggers

// keyTriggerTables names each table whose own key triggers fill its columns of copyEmptyColumns.
func keyTriggerTables(ctx context.Context, pool *store.Pool) ([]string, error) {
	var tables []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(distinct table_name), '{}') from (`+copyKeyTriggersSQL+`) t where fills`).Scan(&tables); err != nil {
		return nil, fmt.Errorf("read which tables have a trigger that fills stored keys: %w", err)
	}
	return tables, nil
}

// copyFilledColumns names each column of copyEmptyColumns that holds a value, in the tables that except
// does not name.
func copyFilledColumns(ctx context.Context, pool *store.Pool, except []string) ([]string, error) {
	meta, err := loadCopyTableMeta(ctx, pool)
	if err != nil {
		return nil, err
	}
	var filled []string
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		if slices.Contains(except, table) {
			continue
		}
		var held, values []string
		for _, column := range copyEmptyOf(table) {
			if meta[table].column(column).Name != "" {
				held = append(held, column)
				values = append(values, "count("+quoteIdent(column)+") > 0")
			}
		}
		if len(held) == 0 {
			continue
		}
		var has []bool
		if err := pool.QueryRow(ctx, fmt.Sprintf("select array[%s] from %s", strings.Join(values, ", "), quoteIdent(table))).Scan(&has); err != nil {
			return nil, fmt.Errorf("look for values in the columns of %s that no server fills: %w", table, err)
		}
		for i, column := range held {
			if has[i] {
				filled = append(filled, table+"."+column)
			}
		}
	}
	return filled, nil
}

// copyKeyFillPausedSQL keeps a server from filling keys on the copy by itself, and takes away what the
// row says of production's fill, some of it in an operator's words.
const copyKeyFillPausedSQL = `update key_fill_control set paused = true, go_on = 0, stopped_because = null, last_repair = null, watched_until = null,
	first_started_at = null, size_at_first_start = null, graph_tuples_paused_at = null, waits_for = null, rest_until = null, rest_by = null`

// emptyStoredKeys empties the columns of copyEmptyColumns in each table that has a key trigger and
// whose rows the copy keeps, and writes nothing to a table where they are empty. The key triggers are
// off by then, and stay off until multiplyCopy fills them or ends, since the scrub, the multiply and the steps after
// it write these tables too. A scrub that goes on after a stop empties them again: a migration runs
// before it, and one that replaces a key trigger turns it on and can then write a private key.
func emptyStoredKeys(ctx context.Context, pool *store.Pool, colTypes map[string]map[string]colTypeInfo, checkpoint *copyScrubCheckpoint) error {
	tables, err := keyTriggerTables(ctx, pool)
	if err != nil {
		return err
	}
	tables = slices.DeleteFunc(tables, func(table string) bool { return copyRules[table].Table == copyRuleOmit })
	if err := inParallel(ctx, copyWriteWorkers, tables, func(ctx context.Context, table string) error {
		if err := emptyKeysOf(ctx, pool, table, colTypes[table]); err != nil {
			return fmt.Errorf("empty the stored keys of %s: %w", table, err)
		}
		return nil
	}); err != nil {
		return err
	}
	const stage = "stored keys"
	if done, err := checkpoint.stage(ctx, stage, nil); err != nil || done {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if colTypes["key_fill_control"] != nil {
		if _, err := tx.Exec(ctx, copyKeyFillPausedSQL); err != nil {
			return fmt.Errorf("pause the server's fill of the stored keys: %w", err)
		}
	}
	return checkpoint.commitStage(ctx, tx, stage, nil)
}

func emptyKeysOf(ctx context.Context, pool *store.Pool, table string, columns map[string]colTypeInfo) error {
	var sets, held []string
	for _, column := range copyEmptyOf(table) {
		if _, ok := columns[column]; ok {
			sets = append(sets, quoteIdent(column)+" = null")
			held = append(held, quoteIdent(column)+" is not null")
		}
	}
	if len(held) == 0 {
		return nil
	}
	where := strings.Join(held, " or ")
	var filled bool
	if err := pool.QueryRow(ctx, fmt.Sprintf("select exists (select from %s where %s)", quoteIdent(table), where)).Scan(&filled); err != nil || !filled {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		resume, err := pauseTriggers(ctx, tx, nil, []string{table})
		if err != nil {
			return err
		}
		return withChecksAside(ctx, tx, table, func() error {
			if _, err := tx.Exec(ctx, fmt.Sprintf("update %s set %s where %s", quoteIdent(table), strings.Join(sets, ", "), where)); err != nil {
				return err
			}
			return resume()
		})
	})
}
