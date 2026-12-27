package store

import (
	"fmt"
	"slices"
)

// RowSecurityForeignKey retains an original foreign key and its explicit stored-protection binding.
// Action and Match values use pg_constraint's single-character catalog codes.
type RowSecurityForeignKey struct {
	Table                   string
	Name                    string
	Columns                 []string
	Parent                  string
	ParentColumns           []string
	OnUpdate                string
	OnDelete                string
	Match                   string
	Deferrable              bool
	InitiallyDeferred       bool
	Validated               bool
	ProtectionColumns       []string
	ParentProtectionColumns []string
	Eligible                bool
	Reason                  string
}

// RowSecurityForeignKeys returns original identities and actions independently of the live catalog.
// A missing live original therefore cannot remove a contraction requirement.
func RowSecurityForeignKeys(classes RowSecurityList, table string) ([]RowSecurityForeignKey, error) {
	entry, found := classes[table]
	if !found {
		return nil, fmt.Errorf("row security: unknown table %q", table)
	}
	var result []RowSecurityForeignKey
	for _, original := range rowSecurityOriginalForeignKeys {
		if original.Table != table {
			continue
		}
		key := original
		key.Columns = slices.Clone(original.Columns)
		key.ParentColumns = slices.Clone(original.ParentColumns)
		if entry.Class == RowSecurityServer && !entry.Source {
			key.Reason = "server-only relation has no request-readable protection key"
			result = append(result, key)
			continue
		}
		if entry.Class == RowSecurityNone {
			key.Reason = "unrestricted identity relation stores no project-owned content"
			result = append(result, key)
			continue
		}
		if key.Name == "delivery_pull_requests_deploy_id_fkey" {
			key.Reason = "unvalidated deploy attribution is an optional association, not the pull request's repository protection parent"
			result = append(result, key)
			continue
		}
		if slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool { return parent.Table == "repo_projects" }) {
			key.Reason = "repository ownership authority is unresolved; legacy routing is not ownership evidence"
			result = append(result, key)
			continue
		}
		switch key.Name {
		case "answer_agreements_ask_id_fkey", "artifact_deletions_artifact_id_fkey", "artifact_retirements_artifact_id_fkey", "artifact_version_counts_artifact_id_fkey",
			"ask_blocks_ask_id_fkey", "ask_block_state_ask_id_fkey", "ask_block_texts_ask_id_fkey", "ask_followers_ask_id_fkey", "ask_rewrites_ask_id_fkey",
			"check_result_retractions_result_id_fkey", "check_results_issue_key_fkey", "check_states_issue_key_fkey", "check_state_serials_issue_key_fkey", "check_state_sets_issue_key_fkey",
			"comment_blocks_comment_id_fkey", "comment_block_state_comment_id_fkey", "comment_block_texts_comment_id_fkey", "comment_mentions_comment_id_fkey", "comment_thread_follows_comment_id_fkey", "comments_issue_key_fkey",
			"definitions_ask_id_fkey", "design_gate_changes_issue_fkey", "design_gate_publications_issue_fkey", "design_gates_issue_fkey",
			"doc_ask_block_authors_artifact_id_fkey", "doc_closed_edit_sources_artifact_id_fkey", "doc_conditional_edit_queue_artifact_id_fkey", "doc_guarded_ranges_artifact_id_fkey", "doc_pending_authors_artifact_id_fkey", "doc_refused_clients_artifact_id_fkey", "doc_retired_clients_artifact_id_fkey",
			"document_blocks_artifact_id_fkey", "document_block_versions_artifact_id_fkey", "document_edit_notices_artifact_id_fkey", "file_text_artifact_id_fkey",
			"going_events_request_id_fkey", "going_plan_landings_run_id_plan_row_fkey", "going_plan_rows_run_id_plan_fkey", "going_plans_run_id_fkey", "going_request_posts_request_id_fkey", "going_request_sources_request_id_fkey", "going_run_events_run_id_fkey", "going_run_steps_run_id_fkey",
			"handoffs_issue_key_fkey", "issue_component_members_issue_key_fkey", "issue_components_issue_key_fkey", "issue_external_links_issue_key_fkey", "issue_resolved_issue_key_fkey", "issue_role_holders_issue_key_fkey", "issue_role_session_holders_issue_key_fkey",
			"item_person_mentions_ask_id_fkey", "item_person_mentions_comment_id_fkey", "item_person_mentions_message_id_fkey", "message_blocks_message_id_fkey", "message_block_state_message_id_fkey", "messages_issue_key_fkey", "push_waits_ask_id_fkey", "user_ask_snooze_ask_id_fkey", "user_issue_state_issue_key_fkey", "write_suggestions_source_issue_key_fkey",
			"ask_block_refs_ask_id_fkey", "comment_block_refs_comment_id_fkey", "message_block_refs_message_id_fkey", "block_refs_artifact_id_fkey", "issue_links_issue_key_fkey", "components_snapshot_id_fkey", "artifacts_issue_key_fkey", "project_access_changes_event_id_fkey", "related_checks_source_issue_key_fkey", "event_write_ids_event_id_fkey", "write_suggestions_source_artifact_id_fkey",
			"issue_last_event_key_fkey", "workflow_run_launch_seals_issue_key_fkey", "workflow_run_launches_issue_key_fkey", "workflow_run_reports_issue_key_run_id_launch_fkey":
			parent, ok := classes[key.Parent]
			if !ok {
				return nil, fmt.Errorf("row security: %s references unclassified %s", key.Name, key.Parent)
			}
			key.Eligible, key.Reason = true, ""
			key.ProtectionColumns = []string{entry.KeyColumn()}
			key.ParentProtectionColumns = []string{parent.KeyColumn()}
		case "asks_issue_key_fkey":
			key.Eligible, key.Reason = true, ""
			key.ProtectionColumns, key.ParentProtectionColumns = []string{entry.KeyColumn()}, []string{classes["issues"].KeyColumn()}
		case "doc_checkpoints_artifact_id_fkey", "doc_snapshots_artifact_id_fkey", "doc_updates_artifact_id_fkey", "document_block_texts_artifact_id_fkey", "document_indexed_versions_artifact_id_fkey", "events_artifact_id_fkey", "events_issue_key_fkey", "events_project_key_fkey", "going_runs_continues_fkey", "post_body_history_comment_id_fkey", "post_body_history_message_id_fkey", "comment_deliveries_comment_id_fkey", "message_deliveries_message_id_fkey":
			key.Reason = "copied protection stays stamped when the referenced row moves"
		case "artifact_reviews_artifact_id_fkey", "artifact_versions_artifact_id_fkey", "asks_artifact_id_fkey", "comments_artifact_id_fkey", "decision_keeps_artifact_id_fkey", "definitions_artifact_id_fkey", "user_document_reads_artifact_id_fkey":
			key.Reason = "conversation-file rows use their own writer rather than the file's current home"
		case "component_depends_project_key_from_id_fkey", "component_depends_project_key_to_id_fkey", "components_source_fkey", "core_outage_effects_project_item_fkey", "legion_event_parts_project_fkey", "project_privacy_acks_project_key_revision_fkey":
			key.Reason = "original foreign key already includes the shared project identity"
		case "check_results_check_artifact_id_fkey", "check_results_check_issue_key_fkey", "issue_links_target_key_fkey":
			key.Reason = "referenced protection is a separate target, not the row's home"
		case "artifacts_project_key_fkey":
			key.Reason = "original project column records explicit document placement; resolved home can instead follow the newest conversation-file version or writer"
		case "request_key_steps_login_idempotency_key_fkey":
			key.Reason = "replay dependency identity is independent of copied answer protection"
		case "search_opened_hits_search_id_fkey":
			key.Reason = "search filters and maker identity use specialized multi-column equality"
		case "architecture_snapshots_project_key_fkey", "architecture_sources_project_key_fkey", "component_facts_project_key_fkey", "components_project_key_fkey", "issue_filings_project_key_fkey", "issues_project_key_fkey", "legion_current_project_fkey", "legion_event_cursors_project_fkey", "legion_observations_project_fkey", "legion_reads_project_fkey", "legion_settings_project_fkey", "near_copy_checks_project_key_fkey", "project_access_project_key_fkey", "project_controllers_project_key_fkey", "project_privacy_preparations_project_key_fkey", "project_role_holder_marks_project_key_fkey", "related_checks_project_key_fkey", "repo_projects_project_fkey", "search_term_stats_project_key_fkey", "search_term_totals_project_key_fkey", "spec_sources_project_key_fkey":
			key.Reason = "original foreign key already references the row's stored project column directly"
		case "ask_followers_node", "asks_node", "comments_node", "document_blocks_node", "block_refs_node":
			key.Reason = "graph node is a representation of this source, not its protection parent"
		case "artifact_reviews_ask_id_fkey":
			key.Reason = "review ask is approval evidence; review protection follows document or review writer"
		case "asks_block_artifact_id_fkey":
			key.Reason = "block anchor is independent of the issue or writer that places the ask"
		case "asks_handed_back_reply_id_fkey":
			key.Reason = "hand-back reply is workflow identity, not the ask's protection parent"
		case "comments_answers_fkey", "comments_reply_to_fkey", "comments_ask_id_fkey", "messages_in_reply_to_fkey":
			key.Reason = "thread pointer does not place the reply; quoted text has separately stamped target protection"
		case "comment_deliveries_reply_id_fkey", "message_deliveries_reply_id_fkey":
			key.Reason = "delivered reply identity does not replace the original copied post protection"
		case "delivery_session_group_members_group_id_fkey":
			key.Reason = "group membership identity does not replace the session's immutable initial home"
		case "issues_parent_key_fkey":
			key.Reason = "issue hierarchy can cross projects; each issue retains its own project"
		case "messages_broadcast_id_fkey":
			key.Reason = "broadcast collects copied message protection; a message keeps its own writer or issue home"
		case "related_checks_source_artifact_id_fkey", "related_checks_source_ask_id_fkey":
			key.Reason = "check records the project resolved at execution; current conversation-file or ask home may later move"
		case "write_suggestions_source_ask_id_fkey":
			key.Reason = "source issue or artifact places the suggestion before the optional ask; conversation-file ask writer may differ"
		case "workflow_run_reports_after_receipt_fkey":
			key.Reason = "earlier receipt of the same run does not place the report; its launch does"
		case "workflow_run_reports_handoff_id_fkey":
			key.Reason = "handoff holds the report's words under its own protection; the launch places the report"
		default:
			return nil, fmt.Errorf("row security: foreign key %s.%s has no explicit protection verdict", table, key.Name)
		}
		result = append(result, key)
	}
	return result, nil
}

func rowSecurityOriginalFK(table, name string, columns []string, parent string, parentColumns []string, updateAction, deleteAction string, validated bool) RowSecurityForeignKey {
	return RowSecurityForeignKey{
		Table: table, Name: name, Columns: columns, Parent: parent, ParentColumns: parentColumns,
		OnUpdate: updateAction, OnDelete: deleteAction, Match: "s", Validated: validated,
	}
}

var rowSecurityOriginalForeignKeys = []RowSecurityForeignKey{
	rowSecurityOriginalFK("access_group_members", "access_group_members_group_name_fkey", []string{"group_name"}, "access_groups", []string{"name"}, "a", "c", true),
	rowSecurityOriginalFK("answer_agreements", "answer_agreements_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("architecture_snapshots", "architecture_snapshots_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("architecture_sources", "architecture_sources_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("artifact_deletions", "artifact_deletions_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("artifact_retirements", "artifact_retirements_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("artifact_reviews", "artifact_reviews_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("artifact_reviews", "artifact_reviews_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("artifacts", "artifacts_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("artifacts", "artifacts_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("artifact_version_counts", "artifact_version_counts_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("artifact_versions", "artifact_versions_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("ask_block_refs", "ask_block_refs_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("ask_blocks", "ask_blocks_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("ask_block_state", "ask_block_state_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("ask_block_texts", "ask_block_texts_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("ask_followers", "ask_followers_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("ask_followers", "ask_followers_node", []string{"node_kind", "node_address"}, "graph_nodes", []string{"kind", "id"}, "a", "a", false),
	rowSecurityOriginalFK("ask_rewrites", "ask_rewrites_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("asks", "asks_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("asks", "asks_block_artifact_id_fkey", []string{"block_artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("asks", "asks_handed_back_reply_id_fkey", []string{"handed_back_reply_id"}, "comments", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("asks", "asks_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("asks", "asks_node", []string{"node_kind", "node_address"}, "graph_nodes", []string{"kind", "id"}, "a", "a", false),
	rowSecurityOriginalFK("block_refs", "block_refs_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("block_refs", "block_refs_node", []string{"node_kind", "node_address"}, "graph_nodes", []string{"kind", "id"}, "a", "a", false),
	rowSecurityOriginalFK("browser_principals", "browser_principals_email_fkey", []string{"email"}, "people", []string{"email"}, "a", "c", true),
	rowSecurityOriginalFK("check_result_retractions", "check_result_retractions_result_id_fkey", []string{"result_id"}, "check_results", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("check_results", "check_results_check_artifact_id_fkey", []string{"check_artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("check_results", "check_results_check_issue_key_fkey", []string{"check_issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("check_results", "check_results_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("check_states", "check_states_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("check_state_serials", "check_state_serials_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("check_state_sets", "check_state_sets_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("ci_check_map_heads", "ci_check_map_heads_map_id_fkey", []string{"map_id"}, "ci_check_maps", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("ci_lane_covers", "ci_lane_covers_generation_fkey", []string{"generation"}, "ci_lane_controls", []string{"generation"}, "a", "a", true),
	rowSecurityOriginalFK("ci_lane_head_holds", "ci_lane_head_holds_generation_fkey", []string{"generation"}, "ci_lane_controls", []string{"generation"}, "a", "a", true),
	rowSecurityOriginalFK("comment_block_refs", "comment_block_refs_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("comment_blocks", "comment_blocks_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("comment_block_state", "comment_block_state_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("comment_block_texts", "comment_block_texts_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("comment_deliveries", "comment_deliveries_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comment_deliveries", "comment_deliveries_reply_id_fkey", []string{"reply_id"}, "comments", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comment_mentions", "comment_mentions_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comments", "comments_answers_fkey", []string{"answers"}, "comments", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comments", "comments_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comments", "comments_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comments", "comments_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("comments", "comments_node", []string{"node_kind", "node_address"}, "graph_nodes", []string{"kind", "id"}, "a", "a", false),
	rowSecurityOriginalFK("comments", "comments_reply_to_fkey", []string{"reply_to"}, "comments", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("comment_thread_follows", "comment_thread_follows_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("component_depends", "component_depends_project_key_from_id_fkey", []string{"project_key", "from_id"}, "components", []string{"project_key", "id"}, "a", "c", true),
	rowSecurityOriginalFK("component_depends", "component_depends_project_key_to_id_fkey", []string{"project_key", "to_id"}, "components", []string{"project_key", "id"}, "a", "c", true),
	rowSecurityOriginalFK("component_facts", "component_facts_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("components", "components_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("components", "components_snapshot_id_fkey", []string{"snapshot_id"}, "architecture_snapshots", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("components", "components_source_fkey", []string{"project_key", "source_id"}, "architecture_sources", []string{"project_key", "id"}, "a", "c", true),
	rowSecurityOriginalFK("core_outage_effects", "core_outage_effects_project_item_fkey", []string{"project", "item"}, "core_outage_items", []string{"project", "item"}, "a", "a", true),
	rowSecurityOriginalFK("dashboard_build_assets", "dashboard_build_assets_build_fkey", []string{"build"}, "dashboard_builds", []string{"build"}, "a", "c", true),
	rowSecurityOriginalFK("dashboard_build_assets", "dashboard_build_assets_path_fkey", []string{"path"}, "dashboard_assets", []string{"path"}, "a", "a", true),
	rowSecurityOriginalFK("decision_keeps", "decision_keeps_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("definitions", "definitions_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("definitions", "definitions_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("delivery_pull_requests", "delivery_pull_requests_deploy_id_fkey", []string{"deploy_id"}, "deploys", []string{"id"}, "a", "a", false),
	rowSecurityOriginalFK("delivery_pull_requests", "delivery_pull_requests_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "n", true),
	rowSecurityOriginalFK("delivery_run_jobs", "delivery_run_jobs_repo_run_id_fkey", []string{"repo", "run_id"}, "delivery_runs", []string{"repo", "run_id"}, "a", "c", true),
	rowSecurityOriginalFK("delivery_session_group_members", "delivery_session_group_members_group_id_fkey", []string{"group_id"}, "delivery_session_groups", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("design_gate_changes", "design_gate_changes_issue_fkey", []string{"issue"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("design_gate_publications", "design_gate_publications_issue_fkey", []string{"issue"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("design_gates", "design_gates_issue_fkey", []string{"issue"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("doc_ask_block_authors", "doc_ask_block_authors_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_checkpoints", "doc_checkpoints_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("doc_closed_edit_sources", "doc_closed_edit_sources_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_conditional_edit_queue", "doc_conditional_edit_queue_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_guarded_ranges", "doc_guarded_ranges_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_pending_authors", "doc_pending_authors_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_refused_clients", "doc_refused_clients_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_retired_clients", "doc_retired_clients_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_settlements_pending", "doc_settlements_pending_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_snapshots", "doc_snapshots_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("document_blocks", "document_blocks_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("document_blocks", "document_blocks_node", []string{"node_kind", "node_address"}, "graph_nodes", []string{"kind", "id"}, "a", "a", false),
	rowSecurityOriginalFK("document_block_texts", "document_block_texts_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("document_block_versions", "document_block_versions_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("document_edit_notices", "document_edit_notices_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("document_indexed_versions", "document_indexed_versions_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("doc_updates", "doc_updates_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("events", "events_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("events", "events_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("events", "events_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("event_write_ids", "event_write_ids_event_id_fkey", []string{"event_id"}, "events", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("file_text", "file_text_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_events", "going_events_request_id_fkey", []string{"request_id"}, "going_requests", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_plan_landings", "going_plan_landings_run_id_plan_row_fkey", []string{"run_id", "plan", "row"}, "going_plan_rows", []string{"run_id", "plan", "row"}, "a", "c", true),
	rowSecurityOriginalFK("going_plan_rows", "going_plan_rows_run_id_plan_fkey", []string{"run_id", "plan"}, "going_plans", []string{"run_id", "plan"}, "a", "c", true),
	rowSecurityOriginalFK("going_plans", "going_plans_run_id_fkey", []string{"run_id"}, "going_runs", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_request_posts", "going_request_posts_request_id_fkey", []string{"request_id"}, "going_requests", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_request_sources", "going_request_sources_request_id_fkey", []string{"request_id"}, "going_requests", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_run_events", "going_run_events_run_id_fkey", []string{"run_id"}, "going_runs", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_run_grants", "going_run_grants_run_id_fkey", []string{"run_id"}, "going_runs", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_run_grants", "going_run_grants_token_id_fkey", []string{"token_id"}, "agent_tokens", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_runs", "going_runs_continues_fkey", []string{"continues"}, "going_runs", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("going_run_steps", "going_run_steps_run_id_fkey", []string{"run_id"}, "going_runs", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("handoffs", "handoffs_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_component_members", "issue_component_members_issue_key_fkey", []string{"issue_key"}, "issue_components", []string{"issue_key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_components", "issue_components_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_external_links", "issue_external_links_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_filings", "issue_filings_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_last_event", "issue_last_event_key_fkey", []string{"key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_links", "issue_links_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_links", "issue_links_target_key_fkey", []string{"target_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_resolved", "issue_resolved_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_role_holders", "issue_role_holders_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issue_role_session_holders", "issue_role_session_holders_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("issues", "issues_parent_key_fkey", []string{"parent_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("issues", "issues_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("item_person_mentions", "item_person_mentions_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("item_person_mentions", "item_person_mentions_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("item_person_mentions", "item_person_mentions_message_id_fkey", []string{"message_id"}, "messages", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("legion_current", "legion_current_project_fkey", []string{"project"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("legion_event_cursors", "legion_event_cursors_project_fkey", []string{"project"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("legion_event_parts", "legion_event_parts_project_fkey", []string{"project"}, "legion_event_cursors", []string{"project"}, "a", "c", true),
	rowSecurityOriginalFK("legion_observations", "legion_observations_project_fkey", []string{"project"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("legion_reads", "legion_reads_project_fkey", []string{"project"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("legion_settings", "legion_settings_project_fkey", []string{"project"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("merge_bot_merges", "merge_bot_merges_repo_staging_fkey", []string{"repo", "staging"}, "merge_bot_stagings", []string{"repo", "id"}, "a", "a", true),
	rowSecurityOriginalFK("merge_bot_pull_request_claims", "merge_bot_pull_request_claims_repo_number_fkey", []string{"repo", "number"}, "pull_request_heads", []string{"repo", "number"}, "c", "c", true),
	rowSecurityOriginalFK("merge_bot_staging_prefixes", "merge_bot_staging_prefixes_repo_staging_fkey", []string{"repo", "staging"}, "merge_bot_stagings", []string{"repo", "id"}, "a", "c", true),
	rowSecurityOriginalFK("message_block_refs", "message_block_refs_message_id_fkey", []string{"message_id"}, "messages", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("message_blocks", "message_blocks_message_id_fkey", []string{"message_id"}, "messages", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("message_block_state", "message_block_state_message_id_fkey", []string{"message_id"}, "messages", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("message_deliveries", "message_deliveries_message_id_fkey", []string{"message_id"}, "messages", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("message_deliveries", "message_deliveries_reply_id_fkey", []string{"reply_id"}, "messages", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("messages", "messages_broadcast_id_fkey", []string{"broadcast_id"}, "broadcasts", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("messages", "messages_in_reply_to_fkey", []string{"in_reply_to"}, "messages", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("messages", "messages_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("near_copy_checks", "near_copy_checks_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("post_body_history", "post_body_history_comment_id_fkey", []string{"comment_id"}, "comments", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("post_body_history", "post_body_history_message_id_fkey", []string{"message_id"}, "messages", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("project_access", "project_access_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("project_access_changes", "project_access_changes_event_id_fkey", []string{"event_id"}, "events", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("project_controllers", "project_controllers_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("project_privacy_acks", "project_privacy_acks_project_key_revision_fkey", []string{"project_key", "revision"}, "project_privacy_preparations", []string{"project_key", "revision"}, "a", "c", true),
	rowSecurityOriginalFK("project_privacy_preparations", "project_privacy_preparations_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("project_role_holder_marks", "project_role_holder_marks_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("pull_request_closes", "pull_request_closes_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("pull_request_deploys", "pull_request_deploys_deploy_id_fkey", []string{"deploy_id"}, "deploys", []string{"id"}, "a", "a", true),
	rowSecurityOriginalFK("pull_request_former_heads", "pull_request_former_heads_repo_number_fkey", []string{"repo", "number"}, "pull_request_heads", []string{"repo", "number"}, "c", "c", true),
	rowSecurityOriginalFK("pull_request_heads", "pull_request_heads_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "n", true),
	rowSecurityOriginalFK("pull_request_texts", "pull_request_texts_repo_number_fkey", []string{"repo", "number"}, "pull_request_heads", []string{"repo", "number"}, "c", "c", true),
	rowSecurityOriginalFK("push_deliveries", "push_deliveries_ask_id_login_fkey", []string{"ask_id", "login"}, "push_waits", []string{"ask_id", "login"}, "a", "c", true),
	rowSecurityOriginalFK("push_deliveries", "push_deliveries_endpoint_fkey", []string{"endpoint"}, "push_subscriptions", []string{"endpoint"}, "a", "c", true),
	rowSecurityOriginalFK("push_subscriptions", "push_subscriptions_login_fkey", []string{"login"}, "people", []string{"email"}, "a", "a", true),
	rowSecurityOriginalFK("push_waits", "push_waits_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("related_checks", "related_checks_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("related_checks", "related_checks_source_artifact_id_fkey", []string{"source_artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("related_checks", "related_checks_source_ask_id_fkey", []string{"source_ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("related_checks", "related_checks_source_issue_key_fkey", []string{"source_issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("repo_projects", "repo_projects_project_fkey", []string{"project"}, "projects", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("request_key_steps", "request_key_steps_login_idempotency_key_fkey", []string{"login", "idempotency_key"}, "request_keys", []string{"login", "idempotency_key"}, "a", "c", true),
	rowSecurityOriginalFK("route_roster_session_projects", "route_roster_session_projects_id_fkey", []string{"id"}, "route_roster", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("search_items_bm25_terms", "search_items_bm25_terms_kind_id_fkey", []string{"kind", "id"}, "search_items", []string{"kind", "id"}, "a", "c", true),
	rowSecurityOriginalFK("search_opened_hits", "search_opened_hits_search_id_fkey", []string{"search_id"}, "search_records", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("search_term_stats", "search_term_stats_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("search_term_totals", "search_term_totals_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("spec_sources", "spec_sources_project_key_fkey", []string{"project_key"}, "projects", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("user_ask_snooze", "user_ask_snooze_ask_id_fkey", []string{"ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("user_document_reads", "user_document_reads_artifact_id_fkey", []string{"artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("user_issue_state", "user_issue_state_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "a", true),
	rowSecurityOriginalFK("workflow_run_launch_seals", "workflow_run_launch_seals_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("workflow_run_launches", "workflow_run_launches_issue_key_fkey", []string{"issue_key"}, "issues", []string{"key"}, "a", "c", true),
	rowSecurityOriginalFK("workflow_run_reports", "workflow_run_reports_after_receipt_fkey", []string{"after_receipt"}, "workflow_run_reports", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("workflow_run_reports", "workflow_run_reports_handoff_id_fkey", []string{"handoff_id"}, "handoffs", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("workflow_run_reports", "workflow_run_reports_issue_key_run_id_launch_fkey", []string{"issue_key", "run_id", "launch"}, "workflow_run_launches", []string{"issue_key", "run_id", "launch"}, "a", "c", true),
	rowSecurityOriginalFK("write_suggestions", "write_suggestions_source_artifact_id_fkey", []string{"source_artifact_id"}, "artifacts", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("write_suggestions", "write_suggestions_source_ask_id_fkey", []string{"source_ask_id"}, "asks", []string{"id"}, "a", "c", true),
	rowSecurityOriginalFK("write_suggestions", "write_suggestions_source_issue_key_fkey", []string{"source_issue_key"}, "issues", []string{"key"}, "a", "c", true),
}
