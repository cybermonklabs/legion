package main

import (
	"context"
	"fmt"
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
// empties them (emptyStoredKeys), and no rule of a table names one.
var copyEmptyColumns = []struct{ columns, tables []string }{
	{[]string{"project_key"}, []string{
		"answer_agreements", "ask_block_state", "ask_block_texts", "ask_blocks", "ask_followers", "ask_rewrites", "asks", "check_state_serials",
		"comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_list_marks", "comment_mentions",
		"comment_thread_follows", "comment_watermarks", "comments", "design_gate_changes", "design_gate_publications", "design_gates",
		"embedding_issue_sources", "event_write_ids", "handoffs", "issue_components", "issue_external_links", "issue_resolved",
		"issue_role_holders", "issue_role_session_holders", "issue_sessions", "issue_task_progress_rules", "issues_never_appended",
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

const copyStepKeyTriggers = "key triggers"

// copyKeyTriggers holds for a trigger t that only fills columns of copyEmptyColumns.
const copyKeyTriggers = `(t.tgname like 'zz\_row\_security\_%' or t.tgname = 'session_titles_writer_source')`

const copyKeyTriggersSQL = `select c.relname::text as table_name, t.tgname::text as name, t.tgenabled::text as enabled
	from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgenabled <> 'D' and ` + copyKeyTriggers

// pauseKeyTriggers turns the key triggers off for every session until resumeKeyTriggers, and keeps the
// mode of each in progress, or nowhere where progress is nil. A second call finds none of them on and
// leaves the first one's record as it is.
func pauseKeyTriggers(ctx context.Context, pool *store.Pool, progress *copyProgress) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if progress != nil {
			if _, err := tx.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record)
				select $1, $2, '', 0, coalesce(jsonb_agg(t), '[]') from (`+copyKeyTriggersSQL+`) t on conflict do nothing`,
				progress.copyID, copyStepKeyTriggers); err != nil {
				return fmt.Errorf("record the modes of the key triggers: %w", err)
			}
		}
		return eachPausedTrigger(ctx, tx, "("+copyKeyTriggersSQL+") t", func(pausedTrigger) string { return "disable" })
	})
}

// resumeKeyTriggers gives each trigger that pauseKeyTriggers turned off its mode again. It deletes the
// record, so without a pause it changes nothing.
func resumeKeyTriggers(ctx context.Context, tx pgx.Tx, progress copyProgress) error {
	if err := eachPausedTrigger(ctx, tx, `(select t.* from public.loadtest_copy_progress p,
		jsonb_to_recordset(p.record) t (table_name text, name text, enabled text) where p.copy_id = $1 and p.step = $2) t`,
		pausedTrigger.mode, progress.copyID, copyStepKeyTriggers); err != nil {
		return fmt.Errorf("turn the key triggers on again: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = $1 and step = $2`, progress.copyID, copyStepKeyTriggers); err != nil {
		return fmt.Errorf("delete the record of the key triggers' modes: %w", err)
	}
	return nil
}

// emptyStoredKeys empties the columns of copyEmptyColumns in each table whose rows the copy keeps, and
// writes nothing to a table where they are empty. It leaves the key triggers off, since the scrub, the
// multiply and the steps after it write these tables too: multiplyCopy turns them on again at its end.
// A scrub without a checkpoint has no record to do that from.
func emptyStoredKeys(ctx context.Context, pool *store.Pool, colTypes map[string]map[string]colTypeInfo, checkpoint *copyScrubCheckpoint) error {
	const stage = "stored keys"
	if done, err := checkpoint.stage(ctx, stage, nil); err != nil || done {
		return err
	}
	var progress *copyProgress
	if checkpoint != nil {
		progress = &checkpoint.progress
	}
	if err := pauseKeyTriggers(ctx, pool, progress); err != nil {
		return err
	}
	var kept []string
	for _, empty := range copyEmptyColumns {
		for _, table := range empty.tables {
			if copyRules[table].Table != copyRuleOmit && colTypes[table] != nil {
				kept = append(kept, table)
			}
		}
	}
	if err := inParallel(ctx, copyWriteWorkers, kept, func(ctx context.Context, table string) error {
		if err := emptyKeysOf(ctx, pool, table, colTypes[table]); err != nil {
			return fmt.Errorf("empty the stored keys of %s: %w", table, err)
		}
		return nil
	}); err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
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
		if _, err := tx.Exec(ctx, fmt.Sprintf("update %s set %s where %s", quoteIdent(table), strings.Join(sets, ", "), where)); err != nil {
			return err
		}
		return resume()
	})
}
