-- A request has no right on the tables that the intake of GitHub's and CI's deliveries fills, on those where the merge bot,
-- the merge window and the intake keep the state of their own work, nor on those where the server keeps what it still owes:
-- counts of references, check states and the recipients of events. The pages that show what they hold read them with the
-- tables' owner's rights.
--
-- A request's write still owes a count of references or a check state, through functions that run as that owner. They write
-- the key that they are given and answer nothing. The functions that only the intake calls take no call from a request.
--
-- No table gets row security here, since that locks each of them against the intake and the merge bot, which write them all
-- the time.
alter function public.backlink_mark_links(text[], text[]) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.backlink_mark_pending(text, text[]) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.check_states_owe(text) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.event_recipients_deleted() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.event_recipients_truncated() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.pull_request_former_heads_close() security definer set search_path = pg_catalog, public, pg_temp;

revoke all on function
  public.backlink_mark_links(text[], text[]),
  public.backlink_mark_pending(text, text[]),
  public.check_scope_owe_issue(text),
  public.check_states_owe(text),
  public.check_states_owe_ci(text),
  public.check_states_owe_commit(text, text),
  public.check_states_rekey_former_heads(text, text, integer),
  public.ci_evidence_repository_id(text),
  public.ci_suite_current(bigint, timestamptz, smallint),
  public.ci_suite_newest_attempt(bigint),
  public.ci_suite_short(bigint, integer),
  public.ci_window_evidence_current(text, text, jsonb),
  public.ci_window_evidence_stamp(text, text),
  public.event_recipients_deleted(),
  public.event_recipients_truncated(),
  public.pull_request_former_heads_close()
  from public;
revoke all on function
  public.check_scope_owe_issue(text),
  public.check_states_owe_ci(text),
  public.check_states_owe_commit(text, text),
  public.check_states_rekey_former_heads(text, text, integer),
  public.ci_evidence_repository_id(text),
  public.ci_suite_current(bigint, timestamptz, smallint),
  public.ci_suite_newest_attempt(bigint),
  public.ci_suite_short(bigint, integer),
  public.ci_window_evidence_current(text, text, jsonb),
  public.ci_window_evidence_stamp(text, text)
  from dispatch_app;
grant execute on function
  public.backlink_mark_links(text[], text[]),
  public.backlink_mark_pending(text, text[]),
  public.check_states_owe(text)
  to dispatch_app;

revoke select, insert, update, delete on
  public.applied_deliveries,
  public.backlink_counts,
  public.backlink_pending,
  public.branch_commits,
  public.check_run_post_attempts,
  public.check_run_verdicts,
  public.check_state_pull_scope_owed,
  public.check_states_owed,
  public.ci_check_map_heads,
  public.ci_check_maps,
  public.ci_check_runs,
  public.ci_check_suites,
  public.ci_commit_statuses,
  public.ci_event_held,
  public.ci_event_parked,
  public.ci_lane_covers,
  public.ci_lane_head_holds,
  public.ci_receipt_debts,
  public.ci_receipt_uncovered,
  public.ci_repair_looks,
  public.ci_repair_needs,
  public.ci_repair_outbox,
  public.ci_workflow_jobs,
  public.ci_workflow_runs,
  public.commit_holds,
  public.commit_pull_reads,
  public.delivery_owed_envelopes,
  public.delivery_session_groups,
  public.deploys,
  public.event_recipients,
  public.merge_bot_judgements,
  public.merge_bot_marks,
  public.merge_bot_outcome_claims,
  public.merge_bot_runner_events,
  public.merge_bot_runner_events_parked,
  public.merge_bot_staging_claims,
  public.merge_bot_tree_claims,
  public.merge_group_cancel_calls,
  public.merge_group_cancel_events,
  public.merge_group_cancel_runs,
  public.merge_window_base_moves_owed,
  public.merge_window_decision_inputs,
  public.merge_window_decisions,
  public.merge_window_event_gaps,
  public.merge_window_event_positions,
  public.merge_window_file_failures,
  public.merge_window_mergeable_attempts,
  public.merge_window_passes,
  public.merge_window_post_attempts,
  public.merge_window_readiness_check_runs,
  public.merge_window_readiness_policy_fences,
  public.merge_window_reconcile_attempts,
  public.merge_window_repairs,
  public.merge_window_verdicts,
  public.pull_request_closes,
  public.pull_request_former_heads,
  public.pull_request_texts,
  public.refs_one_source_seed_cursor
  from dispatch_app;

revoke usage, select, update on sequence
  public.backlink_pending_id_seq,
  public.check_run_post_attempts_id_seq,
  public.check_states_owed_id_seq,
  public.ci_check_map_read_seq,
  public.ci_check_maps_id_seq,
  public.deploys_id_seq,
  public.merge_bot_build_journal_id_seq,
  public.merge_bot_merges_id_seq,
  public.merge_group_cancel_events_id_seq,
  public.merge_window_event_gaps_id_seq,
  public.merge_window_events_id_seq,
  public.merge_window_label_writes_id_seq,
  public.merge_window_post_attempts_id_seq,
  public.pull_request_closes_id_seq
  from dispatch_app;
