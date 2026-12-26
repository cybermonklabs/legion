-- Named graph and repository target grants for operators follow the row policies.
set local lock_timeout = '500ms';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."ask_block_refs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."block_refs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_check_runs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_check_suites" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_commit_statuses" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_merged_head_runs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_workflow_jobs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_workflow_runs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."comment_block_refs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_changes" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_pull_requests" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_run_jobs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_run_warnings" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_runs" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."deploys" to dispatch_reader;
    grant select ("subject_project", "owner", "subject_parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."graph_nodes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."graph_tuples" to dispatch_reader;
    grant select ("project_key") on "public"."issue_resolved" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_bot_outcomes" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_bot_pull_request_claims" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_bot_staging_left" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_bot_tells" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_bot_tree_checks" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_window_events" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_window_label_writes" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."merge_window_stack_lending" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_key", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."message_block_refs" to dispatch_reader;
    grant select ("project_key") on "public"."priority_members" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."priority_nodes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."priority_tuples" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_attribution_moves" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_event_window_checks" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_former_heads" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_heads" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_link_reads" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_reads_owed" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_reviews" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_window_checks" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_window_facts" to dispatch_reader;
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_window_files" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."refs" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."workflow_nodes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "reader_person", "copied_project_keys", "copied_owner_required", "copied_parties", "copied_reader_people") on "public"."workflow_tuples" to dispatch_reader;
  end if;
end
$$;
