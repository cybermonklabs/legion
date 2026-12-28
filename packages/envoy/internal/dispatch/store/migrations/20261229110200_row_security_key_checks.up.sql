-- 20261229110200_row_security_key_checks.up.sql
--
-- Adds to each other keyed table the check that a row has all of its keys. NOT VALID reads no stored row: the
-- server validates the checks once it runs. This takes all of its locks at once and waits for none: where a table
-- is held, the runner starts it again. None of the tables is one that long reads hold.
set local lock_timeout = '500ms';

lock table public.agent_sessions,
    public.check_results,
    public.handoffs,
    public.outbox_role_undelivered_notes,
    public.definitions,
    public.going_requests,
    public.going_request_posts,
    public.going_runs,
    public.going_plans,
    public.going_plan_rows,
    public.request_key_steps,
    public.search_text_versions,
    public.broadcasts,
    public.message_deliveries,
    public.comment_deliveries,
    public.repo_projects,
    public.priority_nodes,
    public.workflow_nodes,
    public.workflow_tuples,
    public.answer_agreements,
    public.architecture_snapshots,
    public.architecture_sources,
    public.artifact_deletions,
    public.artifact_retirements,
    public.artifact_reviews,
    public.artifact_version_counts,
    public.artifact_version_forms,
    public.ask_block_state,
    public.ask_followers,
    public.ask_rewrites,
    public.check_result_retractions,
    public.check_state_serials,
    public.check_state_sets,
    public.check_states,
    public.comment_block_state,
    public.comment_fallback_copies,
    public.comment_list_marks,
    public.comment_mentions,
    public.comment_thread_follows,
    public.comment_watermarks,
    public.component_depends,
    public.component_facts,
    public.core_outage_effects,
    public.core_outage_items,
    public.decision_keeps,
    public.delivery_intents,
    public.design_gate_changes,
    public.design_gate_publications,
    public.design_gates,
    public.doc_ask_block_authors,
    public.doc_checkpoints,
    public.doc_closed_edit_sources,
    public.doc_conditional_edit_queue,
    public.doc_guarded_ranges,
    public.doc_pending_authors,
    public.doc_refused_clients,
    public.doc_retired_clients,
    public.doc_snapshots,
    public.doc_updates,
    public.document_block_versions,
    public.document_edit_notices,
    public.document_indexed_versions,
    public.embedding_issue_sources,
    public.embedding_window_states,
    public.event_write_ids,
    public.file_text,
    public.going_events,
    public.going_plan_landings,
    public.going_request_sources,
    public.going_run_events,
    public.going_run_steps,
    public.issue_external_links,
    public.issue_facts,
    public.issue_filings,
    public.issue_resolved,
    public.issue_role_holders,
    public.issue_role_session_holders,
    public.issue_sessions,
    public.issue_task_progress_rules,
    public.item_person_mentions,
    public.kept_delivery_expiries,
    public.legion_current,
    public.legion_event_cursors,
    public.legion_event_parts,
    public.legion_observations,
    public.legion_reads,
    public.legion_settings,
    public.meaning_vectors,
    public.message_block_state,
    public.message_send_request_keys,
    public.near_copy_checks,
    public.outbox_role_copy_expiries,
    public.post_body_history,
    public.priority_members,
    public.priority_tuples,
    public.project_access,
    public.project_access_changes,
    public.project_controllers,
    public.project_privacy_acks,
    public.project_privacy_preparations,
    public.project_rank_orders,
    public.project_role_holder_marks,
    public.push_waits,
    public.question_document_revisions,
    public.question_owner_revisions,
    public.question_project_revisions,
    public.question_version_revisions,
    public.reference_excerpt_freshness,
    public.reference_excerpt_owed,
    public.related_checks,
    public.request_keys,
    public.route_roster,
    public.search_coverage_issues,
    public.search_items,
    public.search_opened_hits,
    public.search_records,
    public.search_term_queue,
    public.search_term_stats,
    public.search_term_totals,
    public.search_text_versions_spec,
    public.session_owners,
    public.session_titles,
    public.spec_check_results,
    public.spec_check_run_reads,
    public.spec_sources,
    public.user_agent_pin,
    public.user_agent_read,
    public.user_agent_reply_read,
    public.user_agent_state,
    public.user_agent_thread_dismissed,
    public.user_ask_snooze,
    public.user_document_reads,
    public.user_issue_state,
    public.user_threads,
    public.word_questions,
    public.write_suggestions
    in access exclusive mode nowait;

alter table public."agent_sessions" add constraint "agent_sessions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."check_results" add constraint "check_results_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."handoffs" add constraint "handoffs_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."outbox_role_undelivered_notes" add constraint "outbox_role_undelivered_notes_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."definitions" add constraint "definitions_row_security_key_check" check (num_nonnulls("project", owner) = 1 and ("project" is null or ("project" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."going_requests" add constraint "going_requests_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_request_posts" add constraint "going_request_posts_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_runs" add constraint "going_runs_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_plans" add constraint "going_plans_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_plan_rows" add constraint "going_plan_rows_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."request_key_steps" add constraint "request_key_steps_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."search_text_versions" add constraint "search_text_versions_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."broadcasts" add constraint "broadcasts_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."message_deliveries" add constraint "message_deliveries_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."comment_deliveries" add constraint "comment_deliveries_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."repo_projects" add constraint "repo_projects_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."priority_nodes" add constraint "priority_nodes_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."workflow_nodes" add constraint "workflow_nodes_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."workflow_tuples" add constraint "workflow_tuples_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."answer_agreements" add constraint "answer_agreements_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."architecture_snapshots" add constraint "architecture_snapshots_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."architecture_sources" add constraint "architecture_sources_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."artifact_deletions" add constraint "artifact_deletions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."artifact_retirements" add constraint "artifact_retirements_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."artifact_reviews" add constraint "artifact_reviews_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."artifact_version_counts" add constraint "artifact_version_counts_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."artifact_version_forms" add constraint "artifact_version_forms_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."ask_block_state" add constraint "ask_block_state_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."ask_followers" add constraint "ask_followers_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."ask_rewrites" add constraint "ask_rewrites_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."check_result_retractions" add constraint "check_result_retractions_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."check_state_serials" add constraint "check_state_serials_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."check_state_sets" add constraint "check_state_sets_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_key" is not null and target_owner_required is not null and target_parties is not null) not valid;
alter table public."check_states" add constraint "check_states_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_key" is not null and target_owner_required is not null and target_parties is not null) not valid;
alter table public."comment_block_state" add constraint "comment_block_state_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."comment_fallback_copies" add constraint "comment_fallback_copies_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."comment_list_marks" add constraint "comment_list_marks_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."comment_mentions" add constraint "comment_mentions_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."comment_thread_follows" add constraint "comment_thread_follows_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."comment_watermarks" add constraint "comment_watermarks_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."component_depends" add constraint "component_depends_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."component_facts" add constraint "component_facts_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."core_outage_effects" add constraint "core_outage_effects_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."core_outage_items" add constraint "core_outage_items_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."decision_keeps" add constraint "decision_keeps_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."delivery_intents" add constraint "delivery_intents_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."design_gate_changes" add constraint "design_gate_changes_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."design_gate_publications" add constraint "design_gate_publications_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."design_gates" add constraint "design_gates_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."doc_ask_block_authors" add constraint "doc_ask_block_authors_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_checkpoints" add constraint "doc_checkpoints_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_closed_edit_sources" add constraint "doc_closed_edit_sources_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_conditional_edit_queue" add constraint "doc_conditional_edit_queue_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_guarded_ranges" add constraint "doc_guarded_ranges_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_pending_authors" add constraint "doc_pending_authors_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_refused_clients" add constraint "doc_refused_clients_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_retired_clients" add constraint "doc_retired_clients_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_snapshots" add constraint "doc_snapshots_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."doc_updates" add constraint "doc_updates_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."document_block_versions" add constraint "document_block_versions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."document_edit_notices" add constraint "document_edit_notices_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."document_indexed_versions" add constraint "document_indexed_versions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."embedding_issue_sources" add constraint "embedding_issue_sources_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."embedding_window_states" add constraint "embedding_window_states_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."event_write_ids" add constraint "event_write_ids_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."file_text" add constraint "file_text_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."going_events" add constraint "going_events_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_plan_landings" add constraint "going_plan_landings_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_request_sources" add constraint "going_request_sources_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_run_events" add constraint "going_run_events_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."going_run_steps" add constraint "going_run_steps_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."issue_external_links" add constraint "issue_external_links_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."issue_facts" add constraint "issue_facts_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."issue_filings" add constraint "issue_filings_row_security_key_check" check (("project_key" is not null and "project_key" <> '') and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."issue_resolved" add constraint "issue_resolved_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."issue_role_holders" add constraint "issue_role_holders_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."issue_role_session_holders" add constraint "issue_role_session_holders_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."issue_sessions" add constraint "issue_sessions_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."issue_task_progress_rules" add constraint "issue_task_progress_rules_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."item_person_mentions" add constraint "item_person_mentions_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."kept_delivery_expiries" add constraint "kept_delivery_expiries_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."legion_current" add constraint "legion_current_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."legion_event_cursors" add constraint "legion_event_cursors_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."legion_event_parts" add constraint "legion_event_parts_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."legion_observations" add constraint "legion_observations_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."legion_reads" add constraint "legion_reads_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."legion_settings" add constraint "legion_settings_row_security_key_check" check ("project" is not null and "project" <> '') not valid;
alter table public."meaning_vectors" add constraint "meaning_vectors_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."message_block_state" add constraint "message_block_state_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."message_send_request_keys" add constraint "message_send_request_keys_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."near_copy_checks" add constraint "near_copy_checks_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."outbox_role_copy_expiries" add constraint "outbox_role_copy_expiries_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."post_body_history" add constraint "post_body_history_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."priority_members" add constraint "priority_members_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."priority_tuples" add constraint "priority_tuples_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."project_access" add constraint "project_access_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."project_access_changes" add constraint "project_access_changes_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."project_controllers" add constraint "project_controllers_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."project_privacy_acks" add constraint "project_privacy_acks_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."project_privacy_preparations" add constraint "project_privacy_preparations_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."project_rank_orders" add constraint "project_rank_orders_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."project_role_holder_marks" add constraint "project_role_holder_marks_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."push_waits" add constraint "push_waits_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."question_document_revisions" add constraint "question_document_revisions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."question_owner_revisions" add constraint "question_owner_revisions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."question_project_revisions" add constraint "question_project_revisions_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."question_version_revisions" add constraint "question_version_revisions_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."reference_excerpt_freshness" add constraint "reference_excerpt_freshness_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."reference_excerpt_owed" add constraint "reference_excerpt_owed_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."related_checks" add constraint "related_checks_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."request_keys" add constraint "request_keys_row_security_key_check" check ((num_nonnulls("subject_project", owner) = 1 and ("subject_project" is null or ("subject_project" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."route_roster" add constraint "route_roster_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."search_coverage_issues" add constraint "search_coverage_issues_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."search_items" add constraint "search_items_row_security_key_check" check ((num_nonnulls("subject_project", owner) = 1 and ("subject_project" is null or ("subject_project" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."search_opened_hits" add constraint "search_opened_hits_row_security_key_check" check (maker_key is not null and filter_project_keys is not null) not valid;
alter table public."search_records" add constraint "search_records_row_security_key_check" check (maker_key is not null and filter_project_keys is not null) not valid;
alter table public."search_term_queue" add constraint "search_term_queue_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."search_term_stats" add constraint "search_term_stats_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."search_term_totals" add constraint "search_term_totals_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."search_text_versions_spec" add constraint "search_text_versions_spec_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."session_owners" add constraint "session_owners_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."session_titles" add constraint "session_titles_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."spec_check_results" add constraint "spec_check_results_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."spec_check_run_reads" add constraint "spec_check_run_reads_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."spec_sources" add constraint "spec_sources_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."user_agent_pin" add constraint "user_agent_pin_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."user_agent_read" add constraint "user_agent_read_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."user_agent_reply_read" add constraint "user_agent_reply_read_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."user_agent_state" add constraint "user_agent_state_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."user_agent_thread_dismissed" add constraint "user_agent_thread_dismissed_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."user_ask_snooze" add constraint "user_ask_snooze_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
alter table public."user_document_reads" add constraint "user_document_reads_row_security_key_check" check (num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."user_issue_state" add constraint "user_issue_state_row_security_key_check" check ("project_key" is not null and "project_key" <> '') not valid;
alter table public."user_threads" add constraint "user_threads_row_security_key_check" check (num_nonnulls("subject_project", owner) = 1 and ("subject_project" is null or ("subject_project" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."word_questions" add constraint "word_questions_row_security_key_check" check (num_nonnulls("project", owner) = 1 and ("project" is null or ("project" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) not valid;
alter table public."write_suggestions" add constraint "write_suggestions_row_security_key_check" check ((num_nonnulls("project_key", owner) = 1 and ("project_key" is null or ("project_key" <> '' and "parties" is null)) and (owner is null or (owner <> '' and "parties" is not null))) and "target_project_keys" is not null and target_owner_required is not null and target_parties is not null and array_position("target_project_keys", null) is null and not ('' = any("target_project_keys"))) not valid;
