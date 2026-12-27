package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
)

const keptUpkeep = "kept upkeep"
const keptRollback = "kept for a rollback"

type triggerListing struct {
	table, name, function, class string
}

func dispatchTriggers() []triggerListing {
	list := []triggerListing{
		{"issues", "issues_embeddings_enqueue", "embeddings_enqueue_issue", keptUpkeep},
		{"artifact_versions", "artifact_versions_issue_embeddings_enqueue", "embeddings_enqueue_issue_spec", keptUpkeep},
		{"issues", "search_coverage_issues_rows", "search_coverage_issues_refresh", keptUpkeep},
		{"artifacts", "search_coverage_artifacts_rows", "search_coverage_artifacts_refresh", keptUpkeep},
		{"artifact_versions", "search_coverage_artifact_versions_rows", "search_coverage_artifact_versions_refresh", keptUpkeep},
		{"search_coverage_issues", "search_coverage_issue_classes", "search_coverage_issue_classes", keptUpkeep},
		{"server_processes", "server_processes_search_upkeep_off", "search_upkeep_off", keptRollback},
		{"issues", "search_upkeep_issues_update", "search_upkeep_issues_mark", "mark"},
		{"artifacts", "search_upkeep_artifacts_update", "search_upkeep_artifacts_mark", "mark"},
		{"artifact_versions", "search_upkeep_artifact_versions_update", "search_upkeep_artifact_versions_mark", "mark"},
		{"artifact_versions", "search_upkeep_artifact_versions_before_truncate", "search_upkeep_preserve_truncated_markdown", "truncate"},
		{"embedding_queue", "search_upkeep_embedding_queue_before_truncate", "search_upkeep_queue_truncate_refused", "truncate"},

		{"artifact_versions", "artifact_versions_document_search", "artifact_versions_document_search", "keyword"},
		{"artifact_versions", "artifact_versions_issues_search", "artifact_versions_issues_search", "keyword"},
		{"artifacts", "artifacts_ref_key", "artifacts_ref_key", "label"},
		{"embeddings", "embeddings_project_key_label", "embeddings_label_project_key", "label"},
		{"pull_request_texts", "pull_request_texts_keys", "pull_request_texts_keys", "label"},
		{"artifact_versions", "artifact_versions_block_index_owed", "document_block_versions_owe", "block index"},
		{"artifact_versions", "artifact_versions_refs_grammar_owed", "refs_grammar_owe_version", "references"},
		{"artifact_versions", "artifact_versions_refs_forms_owed", "refs_forms_owe_version", "references"},
		{"asks", "asks_refs_grammar_scope_insert", "refs_grammar_owe_ask_scope", "references"},
		{"asks", "asks_refs_grammar_scope_update", "refs_grammar_owe_ask_scope", "references"},
		{"messages", "messages_refs_grammar_owed", "refs_grammar_owe", "references"},
		{"messages", "messages_refs_forms_owed", "refs_forms_owe", "references"},
		{"refs", "refs_forms_owed_delete", "refs_forms_owe_deleted", "references"},
		{"block_refs", "block_refs_refs_forms_owed_delete", "refs_forms_owe_deleted_block_refs", "references"},
		{"comment_block_refs", "comment_block_refs_refs_forms_owed_delete", "refs_forms_owe_deleted_comment_block_refs", "references"},
		{"message_block_refs", "message_block_refs_refs_forms_owed_delete", "refs_forms_owe_deleted_message_block_refs", "references"},
		{"ask_block_refs", "ask_block_refs_refs_forms_owed_delete", "refs_forms_owe_deleted_ask_block_refs", "references"},
		{"refs", "refs_excerpts_owed_notify", "refs_excerpts_owed_notify", "references"},
		{"graph_nodes", "graph_nodes_block_schema_written", "block_schema_changed", "block schema"},
		{"graph_nodes", "graph_nodes_block_schema_removed", "block_schema_changed", "block schema"},
		{"asks", "asks_default_approval_requested_version", "asks_default_approval_requested_version", "document versions"},
		{"asks", "asks_normalize_approval_documents", "asks_normalize_approval_documents", "document versions"},
		{"asks", "asks_normalize_approved_carries_version", "asks_normalize_approved_carries_version", "document versions"},
		{"asks", "asks_written_version", "asks_written_version", "document versions"},
		{"comments", "comments_written_version", "comments_written_version", "document versions"},
		{"artifact_reviews", "artifact_reviews_event_seq", "artifact_reviews_event_seq", "document versions"},
		{"artifact_reviews", "artifact_reviews_content_sha256_insert", "artifact_review_content_sha256_insert", "document versions"},
		{"artifact_reviews", "artifact_reviews_content_sha256_update", "artifact_review_content_sha256_update", "document versions"},
		{"comments", "user_threads_comment", "user_threads_comment", "inbox"},
		{"asks", "user_threads_ask", "user_threads_ask", "inbox"},
		{"messages", "user_threads_message", "user_threads_message", "inbox"},
		{"messages", "user_agent_thread_dismissed_clear", "user_agent_thread_dismissed_clear", "inbox"},
		{"comments", "comments_watermark", "comments_watermark", "inbox"},
		{"comment_mentions", "comment_mentions_watermark", "comment_side_table_watermark", "inbox"},
		{"comment_deliveries", "comment_deliveries_watermark", "comment_side_table_watermark", "inbox"},
		{"events", "events_notify", "events_notify", "events"},
		{"events", "events_session_title", "events_session_title", "events"},
		{"issues", "issues_open_notify", "issues_open_notify", "events"},
		{"document_edit_notices", "document_edit_notices_notify", "document_edit_notices_notify", "delivery"},
		{"delivery_session_group_members", "delivery_session_group_members_changed", "delivery_session_groups_changed", "delivery"},
		{"issue_facts", "issue_facts_changed", "issue_facts_changed", "delivery"},
		{"issue_filings", "issue_filings_changed", "issue_filings_changed", "delivery"},
		{"delivery_intents", "delivery_intents_notify", "delivery_intents_notify", "delivery"},
		{"dashboard_builds", "dashboard_builds_owner_lock_legacy_arrival", "owner_lock_legacy_arrival", "fleet"},
		{"server_processes", "server_processes_owner_lock_legacy_arrival", "owner_lock_legacy_registration", "fleet"},
		{"server_processes", "server_processes_last_live", "dashboard_builds_last_live", "fleet"},
		{"projects", "projects_session_projects_swept", "projects_session_projects_swept", "access"},
		{"projects", "projects_owner_from_default", "projects_owner_from_default", "access"},
		{"projects", "projects_owner_kept", "projects_owner_kept", "access"},
		{"projects", "projects_made_private_reached", "record_project_made_private", "access"},
		{"route_roster", "route_roster_session_projects_sync", "sync_route_roster_session_projects", "access"},
		{"broker_revocations", "broker_revocations_notify", "broker_revocations_notify", "access"},
		{"machine_login_revocations", "machine_login_revocations_notify", "broker_revocations_notify", "access"},
		{"legion_observations", "legion_observations_current", "legion_observations_current", "observations"},
		{"github_read_attempts", "github_read_attempts_notify", "github_read_attempts_notify", "GitHub"},
		{"pull_request_heads", "pull_request_heads_unread_write", "pull_request_heads_unread_write", "GitHub"},
		{"pull_request_heads", "pull_request_heads_older_read", "pull_request_heads_older_read", "GitHub"},
		{"artifact_reviews", "artifact_reviews_carries_version", "artifact_reviews_carries_version", "document versions"},
		{"events", "events_issue_sessions_truncated", "events_issue_sessions_truncated", "events"},
		{"issue_role_holders", "role_holders_mirror", "role_holders_mirror", "delivery"},
		{"events", "events_issue_last_event_insert", "events_issue_last_event_insert", "issue list"},
		{"events", "events_issue_last_event_delete", "events_issue_last_event_delete", "issue list"},
		{"events", "events_issue_last_event_truncate", "events_issue_last_event_truncate", "issue list"},
		{"issues", "issue_folds_insert", "issue_folds_write", "issue list"},
		{"issues", "issue_folds_update", "issue_folds_write", "issue list"},
		{"issues", "issue_folds_delete", "issue_folds_write", "issue list"},
		{"issues", "issue_folds_truncate", "issue_folds_truncate", "issue list"},
		{"issues", "issues_never_appended_insert", "issues_never_appended_write", "issue list"},
		{"issues", "issues_never_appended_update", "issues_never_appended_write", "issue list"},
		{"issues", "issues_never_appended_delete", "issues_never_appended_write", "issue list"},
		{"issues", "issues_never_appended_truncate", "issues_never_appended_truncate", "issue list"},
		{"issues", "issues_key_has_project_prefix", "issues_key_has_project_prefix", "issue list"},
		{"issues", "issues_priority_members_delete", "issues_priority_members_delete", "priorities"},
		{"issues", "issues_priority_members_fields", "issues_priority_members_fields", "priorities"},
		{"issues", "issues_priority_members_insert", "issues_priority_members_recompute", "priorities"},
		{"issues", "issues_priority_members_insert_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"issues", "issues_priority_members_pair", "issues_priority_members_pair", "priorities"},
		{"issues", "issues_priority_members_parent", "issues_priority_members_recompute", "priorities"},
		{"issues", "issues_priority_members_parent_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"issues", "issues_priority_members_rank", "issues_priority_members_rank", "priorities"},
		{"priority_tuples", "priority_tuples_priority_members", "priority_tuples_priority_members_recompute", "priorities"},
		{"priority_tuples", "priority_tuples_priority_members_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"issues", "issues_issue_resolved_insert", "issues_issue_resolved", "priorities"},
		{"issues", "issues_issue_resolved_insert_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"issues", "issues_issue_resolved_update", "issues_issue_resolved", "priorities"},
		{"issues", "issues_issue_resolved_update_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"issue_components", "issue_components_issue_resolved", "issue_components_issue_resolved", "priorities"},
		{"issue_components", "issue_components_issue_resolved_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"issue_components", "issue_components_issue_resolved_moved", "issue_components_issue_resolved", "priorities"},
		{"issue_components", "issue_components_issue_resolved_moved_exclusive", "priority_members_mark_exclusive", "priorities"},
		{"refs_forms_owed", "refs_forms_owed_decisions_relay", "refs_decisions_forms_relay", "references"},
		{"refs_forms_owed", "refs_forms_owed_store_relay", "refs_store_forms_relay", "references"},
		{"refs_forms_owed", "refs_forms_owed_result_relay", "refs_result_forms_relay", "references"},
		{"refs_forms_owed", "refs_forms_owed_one_source_relay", "refs_one_source_relay", "references"},
		{"projects", "projects_question_revisions_changed", "projects_question_revisions", "question map"},
	}
	add := func(table, name, function, class string) {
		list = append(list, triggerListing{table, name, function, class})
	}
	for _, table := range []string{"issues", "artifacts", "artifact_versions", "embeddings", "components", "check_results", "handoffs"} {
		add(table, "search_coverage_"+table+"_truncate", "search_coverage_truncated", keptUpkeep)
		add(table, "search_upkeep_"+table+"_truncate", "search_upkeep_truncated", "truncate")
	}
	for _, event := range []string{"insert", "delete"} {
		for _, table := range []string{"artifact_versions", "components", "check_results", "handoffs"} {
			add(table, "search_coverage_"+table+"_"+event, "search_coverage_count_rows", keptUpkeep)
		}
		for _, table := range []string{"issues", "artifacts", "artifact_versions"} {
			add(table, "search_upkeep_"+table+"_"+event, "search_upkeep_"+table+"_mark", "mark")
		}
		for _, table := range []string{"components", "check_results", "handoffs"} {
			add(table, "search_upkeep_"+table+"_"+event, "search_upkeep_count_rows", "mark")
		}
	}
	for _, table := range []string{"ask_block_refs", "block_refs", "comment_block_refs", "message_block_refs"} {
		add(table, table+"_decisions_forms_owed_insert", "refs_decisions_forms_owe_inserted_"+table, "references")
	}
	for _, event := range []string{"inserted", "updated", "deleted"} {
		add("events", "events_issue_sessions_"+event, "events_issue_sessions_"+event, "events")
	}
	for table, events := range map[string][]string{
		"artifact_deletions": {"changed", "written"},
		"artifact_versions":  {"changed", "written"},
		"artifacts":          {"changed", "deleted", "inserted"},
		"asks":               {"changed", "written"},
		"comments":           {"changed", "deleted"},
		"document_blocks":    {"changed", "deleted", "inserted"},
		"graph_nodes":        {"changed", "deleted", "inserted"},
		"graph_tuples":       {"changed", "deleted", "inserted"},
		"project_access":     {"changed", "written"},
	} {
		for _, event := range events {
			add(table, table+"_question_revisions_"+event, table+"_question_revisions", "question map")
		}
	}
	for _, table := range []string{"asks", "comments"} {
		for _, event := range []string{"insert", "update"} {
			add(table, table+"_refs_grammar_owed_"+event, "refs_grammar_owe", "references")
			add(table, table+"_refs_forms_owed_"+event, "refs_forms_owe", "references")
		}
	}
	for _, event := range []string{"insert", "update", "delete"} {
		add("embeddings", "search_coverage_embeddings_"+event, "search_coverage_count_embeddings", keptUpkeep)
		for _, table := range []string{"embeddings", "embedding_queue"} {
			add(table, "search_upkeep_"+table+"_"+event, "search_upkeep_embedding_rows", "mark")
		}
		for _, table := range []string{"pull_request_reviews", "merge_window_merge_groups", "merge_window_repositories", "pull_request_window_facts", "pull_request_window_checks", "pull_request_event_window_checks"} {
			add(table, "merge_window_notify_"+event, "merge_window_notify", "delivery")
		}
	}
	for _, table := range []string{"asks", "comments", "messages"} {
		add(table, table+"_block_grammar_owed", "block_grammar_owe", "block index")
		add(table, table+"_item_blocks_owed", "item_blocks_owe", "block index")
	}
	for _, event := range []string{"added", "gone", "moved"} {
		add("document_blocks", "document_blocks_asks_refs_forms_"+event, "document_blocks_owe_asks_"+event, "references")
	}
	for _, table := range []string{"issues", "artifact_versions", "comments", "asks", "messages"} {
		add(table, table+"_search", table+"_search", "keyword")
	}
	for _, table := range []string{"issues", "comments", "asks", "messages", "document"} {
		relation := table
		if table == "document" {
			relation = "document_search"
		}
		add(relation, table+"_search_term_queue", table+"_search_term_queue", "keyword")
	}
	for _, table := range []string{"artifacts", "asks", "comments"} {
		add(table, table+"_search_items_queue", "search_items_queue_by_id", "keyword")
	}
	for _, table := range []string{"issues", "messages"} {
		add(table, table+"_search_items_queue", table+"_search_items_queue", "keyword")
	}
	add("document_search", "document_search_items_queue", "document_search_items_queue", "keyword")
	for _, table := range []string{"delivery_pull_requests", "delivery_runs", "delivery_run_jobs", "delivery_session_groups", "delivery_settings"} {
		add(table, table+"_changed", table+"_changed", "delivery")
	}
	add("delivery_pull_requests", "delivery_forget_title_only_keys", "delivery_forget_title_only_keys", "delivery")
	add("embeddings", "meaning_vectors_insert", "meaning_vectors_embedding_insert", "meaning vectors")
	add("embeddings", "meaning_vectors_update", "meaning_vectors_embedding_update", "meaning vectors")
	add("embeddings", "meaning_vectors_relabel", "meaning_vectors_embedding_update", "meaning vectors")
	add("embeddings", "meaning_vectors_clear", "meaning_vectors_embedding_clear_stmt", "meaning vectors")
	add("embeddings", "meaning_vectors_delete", "meaning_vectors_embedding_delete_stmt", "meaning vectors")
	add("embeddings", "meaning_vectors_truncate", "meaning_vectors_embedding_truncate", "meaning vectors")
	for table, owner := range map[string]string{"issues": "issue", "artifacts": "artifact", "comments": "comment", "messages": "message", "asks": "ask"} {
		for _, event := range []string{"changed", "deleted", "insert"} {
			add(table, "meaning_vectors_"+owner+"_"+event, "meaning_vectors_owner_changed", "meaning vectors")
		}
	}
	add("meaning_vectors_fill", "meaning_vectors_fill_progress", "meaning_vectors_fill_progress", "meaning vectors")
	for _, table := range []string{"backlink_marks", "backlink_pending", "backlink_counts", "backlink_count_epochs"} {
		add(table, table+"_guard", "backlink_counts_guard", "backlink counts")
	}
	add("backlink_count_epochs", "backlink_count_epochs_rise", "backlink_count_epochs_rise", "backlink counts")
	for _, table := range []string{"artifacts", "ask_block_refs", "ask_blocks", "block_refs", "comment_block_refs", "comment_blocks", "document_blocks", "graph_nodes", "graph_tuples", "message_block_refs", "message_blocks", "refs"} {
		for _, event := range []string{"insert", "update", "delete"} {
			add(table, "backlink_mark_"+table+"_"+event, "backlink_mark_"+table, "backlink counts")
		}
		add(table, "backlink_mark_"+table+"_truncate", "backlink_mark_truncate", "backlink counts")
	}
	add("check_results", "check_states_owe_check_results", "check_states_owe_result", "check states")
	add("check_result_retractions", "check_states_owe_check_result_retractions", "check_states_owe_retraction", "check states")
	add("check_states_owed", "check_states_owed_notify_later", "check_states_owed_notify_later", "check states")
	for _, event := range []string{"insert", "update", "delete"} {
		add("document_blocks", "check_states_owe_check_block_"+event, "check_states_owe_check_block", "check states")
		add("pull_request_heads", "check_states_owe_head_"+event, "check_states_owe_head", "check states")
		add("issue_role_session_holders", "check_states_owe_ci_role_holders_"+event, "check_states_owe_ci_role_holders", "check states")
	}
	add("issue_external_links", "check_states_owe_external_link_write", "check_states_owe_external_link", "check states")
	add("issue_external_links", "check_states_owe_external_link_update", "check_states_owe_external_link", "check states")
	add("issues", "check_states_owe_issue_tree", "check_states_owe_issue_tree", "check states")
	add("projects", "check_states_owe_project", "check_states_owe_project", "check states")
	add("pull_request_former_heads", "check_states_owe_former_head", "check_states_owe_former_head", "check states")
	add("artifact_reviews", "check_states_owe_verification_approval", "check_states_owe_verification_approval", "check states")
	add("issues", "check_states_owe_reparented_approval", "check_states_owe_reparented_approval", "check states")
	add("projects", "check_states_owe_project_approval_requirement", "check_states_owe_project_approval_requirement", "check states")
	add("check_state_serials", "check_states_notify_unstamped_publication", "check_states_notify_unstamped_publication", "check states")
	add("ci_check_map_heads", "ci_check_map_heads_owe_insert", "ci_check_map_heads_owe", "check states")
	add("ci_check_map_heads", "ci_check_map_heads_owe_update", "ci_check_map_heads_owe", "check states")
	add("pull_request_heads", "pull_request_heads_ci_record_expiry", "pull_request_heads_ci_record_expiry", "GitHub")
	add("pull_request_heads", "pull_request_heads_closed_at", "pull_request_heads_closed_at", "GitHub")
	add("pull_request_heads", "pull_request_former_heads_close", "pull_request_former_heads_close", "GitHub")
	add("pull_request_heads", "pull_request_heads_ci_version", "pull_request_heads_ci_version", "GitHub")
	add("issues", "delivery_rank_issue_revision", "delivery_rank_issue_revision", "delivery")
	add("issue_links", "delivery_rank_link_revision", "delivery_rank_link_revision", "delivery")
	add("project_rank_orders", "delivery_rank_setting_revision", "delivery_rank_setting_revision", "delivery")
	add("projects", "delivery_rank_visibility_revision", "delivery_rank_visibility_revision", "delivery")
	add("comment_watermarks", "comment_watermarks_guard", "comment_watermarks_guard", "inbox")
	add("comment_list_marks", "comment_list_marks_guard", "comment_list_marks_guard", "inbox")
	add("comments", "comments_scope_marks", "comments_scope_marks", "inbox")
	add("asks", "asks_scope_marks", "asks_scope_marks", "inbox")
	add("messages", "messages_scope_marks", "messages_scope_marks", "inbox")
	add("artifacts", "artifacts_scope_marks", "artifacts_scope_marks", "inbox")
	add("graph_nodes", "graph_nodes_scope_marks_insert", "graph_nodes_scope_marks", "inbox")
	add("graph_nodes", "graph_nodes_scope_marks_delete", "graph_nodes_scope_marks", "inbox")
	add("graph_nodes", "graph_nodes_scope_marks_update", "graph_nodes_scope_marks", "inbox")
	add("people", "people_signin_epoch_advance", "people_signin_epoch_advance", "access")
	add("request_keys", "request_keys_wire_answer", "request_keys_wire_answer", "keyed writes")
	add("merge_bot_stagings", "merge_bot_staging_prefix_index", "merge_bot_index_staging_prefixes", "merge bot")
	add("merge_bot_tells", "merge_bot_notice_told", "merge_bot_mark_notice_told", "merge bot")
	add("artifact_versions", "artifact_versions_version_count_insert", "artifact_versions_version_count", "version counts")
	add("artifact_versions", "artifact_versions_version_count_delete", "artifact_versions_version_count", "version counts")
	add("artifact_versions", "artifact_versions_file_text", "artifact_versions_file_text", "file text")
	add("pull_request_window_facts", "pull_request_window_unread_causes", "pull_request_window_unread_causes", "delivery")
	add("pull_request_window_checks", "pull_request_window_checks_version", "pull_request_window_checks_version", "delivery")
	add("pull_request_window_checks", "pull_request_window_checks_cause_insert", "pull_request_window_checks_cause", "delivery")
	add("pull_request_window_checks", "pull_request_window_checks_cause_update", "pull_request_window_checks_cause", "delivery")
	add("pull_request_event_window_checks", "pull_request_event_window_checks_version", "pull_request_window_checks_version", "delivery")
	add("pull_request_event_window_checks", "pull_request_event_window_checks_cause_insert", "pull_request_event_window_checks_cause", "delivery")
	add("pull_request_event_window_checks", "pull_request_event_window_checks_cause_update", "pull_request_event_window_checks_cause", "delivery")
	add("merge_window_events", "merge_window_events_notify", "merge_window_notify", "delivery")
	add("merge_window_dispatch_changes", "merge_window_dispatch_changes_notify", "merge_window_notify", "delivery")
	add("events", "merge_window_event_rows", "merge_window_event_rows", "delivery")
	add("design_gate_changes", "merge_window_design_gate_rows", "merge_window_design_gate_rows", "delivery")
	add("workflow_nodes", "merge_window_workflow_rows", "merge_window_workflow_rows", "delivery")
	add("merge_bot_stagings", "merge_window_group_rows", "merge_window_group_rows", "delivery")
	add("pull_request_heads", "pull_request_moves_owe_insert", "pull_request_moves_owe", "GitHub")
	add("pull_request_heads", "pull_request_moves_owe_update", "pull_request_moves_owe", "GitHub")
	add("github_rate_limits", "github_rate_limits_write", "github_rate_limits_write", "GitHub")
	add("server_processes", "server_processes_joined", "server_processes_membership_notify", "fleet")
	add("server_processes", "server_processes_left", "server_processes_membership_notify", "fleet")
	add("server_build_announcements", "server_build_announcements_notify", "server_build_announcements_notify", "fleet")
	add("search_items_queue", "search_items_queue_notify", "search_items_queue_notify", "keyword")
	add("search_items", "search_items_bm25_terms_insert", "search_items_bm25_terms_write", "keyword")
	add("search_items", "search_items_bm25_terms_update", "search_items_bm25_terms_write", "keyword")
	add("artifact_versions", "task_progress_owe_versions", "task_progress_owe", "task progress")
	add("issues", "task_progress_owe_issues", "task_progress_owe", "task progress")
	return list
}

const dispatchTriggerQuery = `
select c.relname || '.' || t.tgname || ' -> ' ||
       case when p.pronamespace = 'public'::regnamespace then p.proname else p.oid::regprocedure::text end
from pg_trigger t
join pg_class c on c.oid = t.tgrelid
join pg_proc p on p.oid = t.tgfoid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal`

func TestEveryTriggerOfTheSchemaIsListed(t *testing.T) {
	t.Parallel()
	ctx, db := migratedTriggerSchema(t)
	var want []string
	for _, trigger := range dispatchTriggers() {
		want = append(want, trigger.table+"."+trigger.name+" -> "+trigger.function)
	}
	compareCatalogLists(t, catalogList(t, ctx, db, dispatchTriggerQuery), want)
}

var droppedObjects = []string{
	"function embeddings_enqueue_issue()",
	"function embeddings_enqueue_issue_spec()",
	"function embeddings_enqueue(text, text, text)",
	"function embeddings_enqueue_window(text, text, text, text[])",
	"function search_coverage_issue_refresh(text)",
	"function search_coverage_issue_inputs(text, timestamp with time zone, text, xid)",
	"function search_coverage_issues_refresh()",
	"function search_coverage_artifacts_refresh()",
	"function search_coverage_artifact_versions_refresh()",
	"function search_coverage_count_rows()",
	"function search_coverage_count_embeddings()",
	"function search_coverage_truncated()",
	"function search_coverage_issue_classes()",
	"function search_upkeep_off()",
	"relation search_coverage_counts",
	"relation search_coverage_deltas",
	"relation search_coverage_issues",
	"relation search_coverage_filled",
	"column embeddings.next_attempt_at",
	"column embeddings.attempt_count",
	"column embeddings.confirmed_failures",
	"column embeddings.dead",
	"column embeddings.dead_model",
	"relation embeddings_pending",
	"relation embeddings_window_unembedded_since",
	"relation embeddings_window_embedded_since",
	"relation embeddings_dead_model",
}

const contractCatalog = `
with kept_tables(oid) as (
  select oid from pg_class where relnamespace = 'public'::regnamespace
    and relname in ('search_coverage_counts', 'search_coverage_deltas', 'search_coverage_issues', 'search_coverage_filled')
)
select 'trigger ' || c.relname || '.' || t.tgname
from pg_trigger t join pg_class c on c.oid = t.tgrelid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
union all
select 'function ' || proname || '(' || oidvectortypes(proargtypes) || ')'
from pg_proc where pronamespace = 'public'::regnamespace
union all
select 'relation ' || c.relname from pg_class c
where c.relnamespace = 'public'::regnamespace
  and not exists (select from pg_index i join kept_tables k on k.oid = i.indrelid where i.indexrelid = c.oid)
  and not exists (select from pg_depend d join kept_tables k on k.oid = d.refobjid
                  where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype in ('a', 'i') and c.relkind = 'S')
union all
select 'column ' || c.relname || '.' || a.attname from pg_attribute a join pg_class c on c.oid = a.attrelid
where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f') and a.attnum > 0
  and not a.attisdropped and c.oid not in (select oid from kept_tables)
union all
select 'constraint ' || coalesce(c.relname || '.', '') || k.conname
from pg_constraint k left join pg_class c on c.oid = k.conrelid
where k.connamespace = 'public'::regnamespace and k.conrelid not in (select oid from kept_tables)
  -- PostgreSQL 18 exposes NOT NULL as a constraint. Like a default, it belongs to its column.
  and not exists (
    select from pg_attribute a where c.relname = 'embeddings' and k.contype = 'n'
      and a.attrelid = c.oid and k.conkey = array[a.attnum]
      and a.attname in ('next_attempt_at', 'attempt_count', 'confirmed_failures', 'dead', 'dead_model')
  )
union all
select 'type ' || typname from pg_type
where typnamespace = 'public'::regnamespace and typtype in ('d', 'e', 'r', 'm')`

func TestTheDropScriptIsSectionThreesList(t *testing.T) {
	t.Parallel()
	ctx, db := migratedTriggerSchema(t)
	before := catalogList(t, ctx, db, contractCatalog)
	applyTriggerDrop(t, ctx, db)
	after := catalogList(t, ctx, db, contractCatalog)
	want := slices.Clone(droppedObjects)
	for _, trigger := range dispatchTriggers() {
		if trigger.class == keptUpkeep || trigger.class == keptRollback {
			want = append(want, "trigger "+trigger.table+"."+trigger.name)
		}
	}
	compareCatalogLists(t, catalogDifference(before, after), want)
	compareCatalogLists(t, catalogDifference(after, before), nil)
}

func TestTheUpkeepTriggersAreCaAfterCommitsList(t *testing.T) {
	t.Parallel()
	ctx, db := migratedTriggerSchema(t)
	const query = dispatchTriggerQuery + ` and p.prosrc ~* '\m(embeddings_enqueue|search_coverage_issue_refresh)\s*\(|\m(insert\s+into|update|delete\s+from|truncate(\s+table)?)\s+(public\.)?search_coverage_deltas\M'`
	var want []string
	for _, trigger := range dispatchTriggers() {
		if trigger.class == keptUpkeep {
			want = append(want, trigger.table+"."+trigger.name+" -> "+trigger.function)
		}
	}
	compareCatalogLists(t, catalogList(t, ctx, db, query), want)
	applyTriggerDrop(t, ctx, db)
	compareCatalogLists(t, catalogList(t, ctx, db, query), nil)
}

func migratedTriggerSchema(t *testing.T) (context.Context, *Store) {
	t.Helper()
	return t.Context(), openMigratedTestStore(t, latestVersion)
}

func applyTriggerDrop(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
		t.Fatalf("apply kepttriggers/drop.sql: %v", err)
	}
}

func catalogList(t *testing.T, ctx context.Context, db *Store, query string) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func catalogDifference(left, right []string) []string {
	present := make(map[string]bool, len(right))
	for _, item := range right {
		present[item] = true
	}
	var difference []string
	for _, item := range left {
		if !present[item] {
			difference = append(difference, item)
		}
	}
	slices.Sort(difference)
	return difference
}

func compareCatalogLists(t *testing.T, got, want []string) {
	t.Helper()
	if extra := catalogDifference(got, want); len(extra) != 0 {
		t.Errorf("unexpected catalog entries: %q", extra)
	}
	if missing := catalogDifference(want, got); len(missing) != 0 {
		t.Errorf("missing catalog entries: %q", missing)
	}
}
