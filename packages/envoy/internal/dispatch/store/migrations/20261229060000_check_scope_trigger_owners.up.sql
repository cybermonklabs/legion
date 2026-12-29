-- 20261229060000_check_scope_trigger_owners.up.sql — a write marks the checks of every issue that it concerns, whoever
-- makes it.
--
-- These trigger functions look for the issues whose checks a write can change. With the rights of the writer they miss
-- each issue that a row policy hides from the writer. Its checks are then not settled again, and no error says so. So
-- they run as their owner. They answer nothing to the writer. What they call runs with their rights then, so the
-- functions below them keep the rights of their callers.
--
-- search_path names public before pg_temp, so each table in their texts is the one in public.
--
-- create or replace function takes both back, unless the new text says them again
-- (TestAReplacedFunctionKeepsRunningAsItsOwner).
--
-- PostgreSQL asks for EXECUTE on a trigger's function when the trigger is made, not when it fires. A role that may
-- execute one of these functions can bind it to a table of its own, whose column types bring that role's casts, and
-- those then run as the owner. These trigger functions of Dispatch's own migrations lose PUBLIC execution, also those that
-- run with the writer's rights, because a binding stays when a later migration turns its function over to its owner.
--
-- A trigger that stands on another owner's table keeps firing without EXECUTE, so the migration refuses to run beside
-- one. It cannot see a trigger that an open transaction has made.
--
-- Only the rights of functions change. That locks no table, and an image rollback needs nothing.
--
revoke execute on function public.artifact_deletions_question_revisions() from public;
revoke execute on function public.artifact_review_content_sha256_insert() from public;
revoke execute on function public.artifact_review_content_sha256_update() from public;
revoke execute on function public.artifact_reviews_carries_version() from public;
revoke execute on function public.artifact_reviews_event_seq() from public;
revoke execute on function public.artifact_versions_authors_shape() from public;
revoke execute on function public.artifact_versions_document_search() from public;
revoke execute on function public.artifact_versions_file_text() from public;
revoke execute on function public.artifact_versions_issues_search() from public;
revoke execute on function public.artifact_versions_question_revisions() from public;
revoke execute on function public.artifact_versions_search() from public;
revoke execute on function public.artifact_versions_version_count() from public;
revoke execute on function public.artifacts_question_revisions() from public;
revoke execute on function public.artifacts_ref_key() from public;
revoke execute on function public.artifacts_scope_marks() from public;
revoke execute on function public.asks_default_approval_requested_version() from public;
revoke execute on function public.asks_normalize_approval_documents() from public;
revoke execute on function public.asks_normalize_approved_carries_version() from public;
revoke execute on function public.asks_question_revisions() from public;
revoke execute on function public.asks_scope_marks() from public;
revoke execute on function public.asks_search() from public;
revoke execute on function public.asks_search_term_queue() from public;
revoke execute on function public.asks_written_version() from public;
revoke execute on function public.backlink_count_epochs_rise() from public;
revoke execute on function public.backlink_counts_guard() from public;
revoke execute on function public.backlink_mark_artifacts() from public;
revoke execute on function public.backlink_mark_ask_block_refs() from public;
revoke execute on function public.backlink_mark_ask_blocks() from public;
revoke execute on function public.backlink_mark_block_refs() from public;
revoke execute on function public.backlink_mark_comment_block_refs() from public;
revoke execute on function public.backlink_mark_comment_blocks() from public;
revoke execute on function public.backlink_mark_document_blocks() from public;
revoke execute on function public.backlink_mark_graph_nodes() from public;
revoke execute on function public.backlink_mark_graph_tuples() from public;
revoke execute on function public.backlink_mark_message_block_refs() from public;
revoke execute on function public.backlink_mark_message_blocks() from public;
revoke execute on function public.backlink_mark_refs() from public;
revoke execute on function public.backlink_mark_truncate() from public;
revoke execute on function public.block_grammar_owe() from public;
revoke execute on function public.block_schema_changed() from public;
revoke execute on function public.broker_revocations_notify() from public;
revoke execute on function public.check_scope_owe_applicability() from public;
revoke execute on function public.check_scope_owe_document_version() from public;
revoke execute on function public.check_scope_owe_former_head() from public;
revoke execute on function public.check_scope_owe_head() from public;
revoke execute on function public.check_scope_owe_link() from public;
revoke execute on function public.check_scope_owe_window_repository() from public;
revoke execute on function public.check_states_notify_unstamped_publication() from public;
revoke execute on function public.check_states_owe_check_block() from public;
revoke execute on function public.check_states_owe_ci_role_holders() from public;
revoke execute on function public.check_states_owe_external_link() from public;
revoke execute on function public.check_states_owe_former_head() from public;
revoke execute on function public.check_states_owe_head() from public;
revoke execute on function public.check_states_owe_issue_tree() from public;
revoke execute on function public.check_states_owe_merge_basis() from public;
revoke execute on function public.check_states_owe_project() from public;
revoke execute on function public.check_states_owe_project_approval_requirement() from public;
revoke execute on function public.check_states_owe_reparented_approval() from public;
revoke execute on function public.check_states_owe_result() from public;
revoke execute on function public.check_states_owe_retraction() from public;
revoke execute on function public.check_states_owe_verification_approval() from public;
revoke execute on function public.check_states_owed_notify_later() from public;
revoke execute on function public.ci_check_map_heads_owe() from public;
revoke execute on function public.comment_list_marks_guard() from public;
revoke execute on function public.comment_side_table_watermark() from public;
revoke execute on function public.comment_watermarks_guard() from public;
revoke execute on function public.comments_question_revisions() from public;
revoke execute on function public.comments_scope_marks() from public;
revoke execute on function public.comments_search() from public;
revoke execute on function public.comments_search_term_queue() from public;
revoke execute on function public.comments_watermark() from public;
revoke execute on function public.comments_written_version() from public;
revoke execute on function public.dashboard_builds_last_live() from public;
revoke execute on function public.delivery_forget_title_only_keys() from public;
revoke execute on function public.delivery_intents_notify() from public;
revoke execute on function public.delivery_pull_requests_changed() from public;
revoke execute on function public.delivery_rank_commit_inputs() from public;
revoke execute on function public.delivery_rank_issue_revision() from public;
revoke execute on function public.delivery_rank_link_revision() from public;
revoke execute on function public.delivery_rank_queue_inputs() from public;
revoke execute on function public.delivery_rank_setting_revision() from public;
revoke execute on function public.delivery_rank_visibility_revision() from public;
revoke execute on function public.delivery_run_jobs_changed() from public;
revoke execute on function public.delivery_runs_changed() from public;
revoke execute on function public.delivery_session_groups_changed() from public;
revoke execute on function public.delivery_settings_changed() from public;
revoke execute on function public.document_block_versions_owe() from public;
revoke execute on function public.document_blocks_owe_asks_added() from public;
revoke execute on function public.document_blocks_owe_asks_gone() from public;
revoke execute on function public.document_blocks_owe_asks_moved() from public;
revoke execute on function public.document_blocks_question_revisions() from public;
revoke execute on function public.document_edit_notices_notify() from public;
revoke execute on function public.document_search_items_queue() from public;
revoke execute on function public.document_search_term_queue() from public;
revoke execute on function public.embeddings_enqueue_issue() from public;
revoke execute on function public.embeddings_enqueue_issue_spec() from public;
revoke execute on function public.embeddings_label_project_key() from public;
revoke execute on function public.embeddings_write_counts_append() from public;
revoke execute on function public.event_recipients_deleted() from public;
revoke execute on function public.event_recipients_truncated() from public;
revoke execute on function public.events_issue_last_event_delete() from public;
revoke execute on function public.events_issue_last_event_insert() from public;
revoke execute on function public.events_issue_last_event_truncate() from public;
revoke execute on function public.events_issue_sessions_deleted() from public;
revoke execute on function public.events_issue_sessions_inserted() from public;
revoke execute on function public.events_issue_sessions_truncated() from public;
revoke execute on function public.events_issue_sessions_updated() from public;
revoke execute on function public.events_notify() from public;
revoke execute on function public.events_session_title() from public;
revoke execute on function public.forget_pull_request_base_observation() from public;
revoke execute on function public.github_rate_limits_write() from public;
revoke execute on function public.github_read_attempts_notify() from public;
revoke execute on function public.graph_nodes_question_revisions() from public;
revoke execute on function public.graph_nodes_scope_marks() from public;
revoke execute on function public.graph_tuples_question_revisions() from public;
revoke execute on function public.issue_components_issue_resolved() from public;
revoke execute on function public.issue_facts_changed() from public;
revoke execute on function public.issue_filings_changed() from public;
revoke execute on function public.issue_folds_truncate() from public;
revoke execute on function public.issue_folds_write() from public;
revoke execute on function public.issues_issue_resolved() from public;
revoke execute on function public.issues_key_has_project_prefix() from public;
revoke execute on function public.issues_never_appended_truncate() from public;
revoke execute on function public.issues_never_appended_write() from public;
revoke execute on function public.issues_open_notify() from public;
revoke execute on function public.issues_search() from public;
revoke execute on function public.issues_search_items_queue() from public;
revoke execute on function public.issues_search_term_queue() from public;
revoke execute on function public.item_blocks_owe() from public;
revoke execute on function public.legion_observations_current() from public;
revoke execute on function public.meaning_vectors_embedding_clear_stmt() from public;
revoke execute on function public.meaning_vectors_embedding_delete_stmt() from public;
revoke execute on function public.meaning_vectors_embedding_insert() from public;
revoke execute on function public.meaning_vectors_embedding_truncate() from public;
revoke execute on function public.meaning_vectors_embedding_update() from public;
revoke execute on function public.meaning_vectors_fill_progress() from public;
revoke execute on function public.meaning_vectors_owner_changed() from public;
revoke execute on function public.merge_bot_index_staging_prefixes() from public;
revoke execute on function public.merge_bot_mark_notice_told() from public;
revoke execute on function public.merge_window_design_gate_rows() from public;
revoke execute on function public.merge_window_event_rows() from public;
revoke execute on function public.merge_window_group_rows() from public;
revoke execute on function public.merge_window_notify() from public;
revoke execute on function public.merge_window_workflow_rows() from public;
revoke execute on function public.messages_scope_marks() from public;
revoke execute on function public.messages_search() from public;
revoke execute on function public.messages_search_items_queue() from public;
revoke execute on function public.messages_search_term_queue() from public;
revoke execute on function public.owe_workflow_task_readiness_trunk() from public;
revoke execute on function public.owe_workflow_task_readiness_write() from public;
revoke execute on function public.owner_lock_legacy_arrival() from public;
revoke execute on function public.owner_lock_legacy_registration() from public;
revoke execute on function public.people_signin_epoch_advance() from public;
revoke execute on function public.project_access_question_revisions() from public;
revoke execute on function public.projects_owner_from_default() from public;
revoke execute on function public.projects_owner_kept() from public;
revoke execute on function public.projects_question_revisions() from public;
revoke execute on function public.projects_session_projects_swept() from public;
revoke execute on function public.pull_request_event_window_checks_cause() from public;
revoke execute on function public.pull_request_former_heads_close() from public;
revoke execute on function public.pull_request_heads_ci_record_expiry() from public;
revoke execute on function public.pull_request_heads_ci_version() from public;
revoke execute on function public.pull_request_heads_closed_at() from public;
revoke execute on function public.pull_request_heads_older_read() from public;
revoke execute on function public.pull_request_heads_unread_write() from public;
revoke execute on function public.pull_request_moves_owe() from public;
revoke execute on function public.pull_request_texts_keys() from public;
revoke execute on function public.pull_request_window_checks_cause() from public;
revoke execute on function public.pull_request_window_checks_version() from public;
revoke execute on function public.pull_request_window_unread_causes() from public;
revoke execute on function public.qualified_need_reader_floor() from public;
revoke execute on function public.qualified_need_track_legacy_instance() from public;
revoke execute on function public.record_launch_team_lifecycle() from public;
revoke execute on function public.record_project_made_private() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_ask_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_comment_block_refs() from public;
revoke execute on function public.refs_decisions_forms_owe_inserted_message_block_refs() from public;
revoke execute on function public.refs_decisions_forms_relay() from public;
revoke execute on function public.refs_excerpts_owed_notify() from public;
revoke execute on function public.refs_forms_owe() from public;
revoke execute on function public.refs_forms_owe_deleted() from public;
revoke execute on function public.refs_forms_owe_deleted_ask_block_refs() from public;
revoke execute on function public.refs_forms_owe_deleted_block_refs() from public;
revoke execute on function public.refs_forms_owe_deleted_comment_block_refs() from public;
revoke execute on function public.refs_forms_owe_deleted_message_block_refs() from public;
revoke execute on function public.refs_forms_owe_version() from public;
revoke execute on function public.refs_grammar_owe() from public;
revoke execute on function public.refs_grammar_owe_ask_scope() from public;
revoke execute on function public.refs_grammar_owe_version() from public;
revoke execute on function public.refs_one_source_relay() from public;
revoke execute on function public.refs_result_forms_relay() from public;
revoke execute on function public.refs_store_forms_relay() from public;
revoke execute on function public.refuse_reclaim_of_run_report_acceptance_key() from public;
revoke execute on function public.refuse_reclaim_of_run_report_key() from public;
revoke execute on function public.request_keys_wire_answer() from public;
revoke execute on function public.role_holders_mirror() from public;
revoke execute on function public.search_coverage_artifact_versions_refresh() from public;
revoke execute on function public.search_coverage_artifacts_refresh() from public;
revoke execute on function public.search_coverage_count_embeddings() from public;
revoke execute on function public.search_coverage_count_rows() from public;
revoke execute on function public.search_coverage_issue_classes() from public;
revoke execute on function public.search_coverage_issues_refresh() from public;
revoke execute on function public.search_coverage_truncated() from public;
revoke execute on function public.search_items_bm25_terms_write() from public;
revoke execute on function public.search_items_queue_by_id() from public;
revoke execute on function public.search_items_queue_notify() from public;
revoke execute on function public.search_items_word_counts_after_delete() from public;
revoke execute on function public.search_items_word_counts_after_insert() from public;
revoke execute on function public.search_items_word_counts_after_update() from public;
revoke execute on function public.server_build_announcements_notify() from public;
revoke execute on function public.server_processes_membership_notify() from public;
revoke execute on function public.sync_route_roster_session_projects() from public;
revoke execute on function public.task_progress_owe() from public;
revoke execute on function public.user_agent_thread_dismissed_clear() from public;
revoke execute on function public.user_threads_ask() from public;
revoke execute on function public.user_threads_comment() from public;
revoke execute on function public.user_threads_message() from public;
revoke execute on function public.workflow_review_checks_notify() from public;

do $bindings$
declare
  foreign_triggers text;
begin
  select string_agg(format('%I on %I.%I, which %I owns, runs public.%I()',
           t.tgname, n.nspname, c.relname, pg_catalog.pg_get_userbyid(c.relowner), p.proname),
           '; ' order by n.nspname, c.relname, t.tgname)
    into foreign_triggers
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_get_userbyid(c.relowner) <> current_user;
  if foreign_triggers is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a trigger on a table that %I does not own could run its owner''s code as %I: %s; remove each such trigger, then migrate again',
        current_user, current_user, foreign_triggers);
  end if;
end
$bindings$;

alter function public.check_scope_owe_applicability() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_scope_owe_document_version() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_scope_owe_former_head() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_scope_owe_head() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_scope_owe_link() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_scope_owe_window_repository() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_states_owe_issue_tree() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_states_owe_merge_basis() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_states_owe_project() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_states_owe_project_approval_requirement() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_states_owe_reparented_approval() security definer set search_path = pg_catalog, public, pg_temp;

alter function public.check_states_owe_verification_approval() security definer set search_path = pg_catalog, public, pg_temp;
