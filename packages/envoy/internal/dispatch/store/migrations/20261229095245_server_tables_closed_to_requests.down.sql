-- Run by hand. It gives requests back what 20261225163000_request_roles gave them. A server whose requests work as
-- dispatch_app then reads and writes these tables with no row policy.
grant select, insert, update, delete on table
  public.access_groups, public.agent_read_tokens, public.agent_tokens, public.block_index_event_cursors,
  public.browser_principals, public.check_run_post_attempts, public.check_run_verdicts, public.ci_event_parked,
  public.ci_event_projections, public.ci_loss_interior_scan, public.ci_loss_recovery, public.ci_reconcile_passes,
  public.dashboard_assets, public.dashboard_build_assets, public.delivery_owed_envelopes,
  public.delivery_rank_order_wakes, public.duty_holds, public.duty_passes, public.embedder_active,
  public.embeddings_rate_limit, public.embeddings_write_counts, public.event_horizon, public.github_connections,
  public.github_pending_links, public.github_rate_limits, public.github_read_attempts, public.github_read_claims,
  public.github_reader_proofs, public.github_repository_generations, public.github_repository_visibility,
  public.github_snippet_files, public.github_snippet_refs, public.going_run_grants, public.graph_backfill_horizon,
  public.issue_facts_computed, public.issue_facts_cursor, public.machine_login_revocations,
  public.merge_bot_runner_event_failures, public.merge_bot_runner_event_positions, public.merge_bot_runner_events,
  public.merge_bot_runner_events_parked, public.merge_group_cancel_calls, public.merge_group_cancel_events,
  public.merge_group_cancel_runs, public.merge_window_base_moves_owed, public.merge_window_decision_inputs,
  public.merge_window_decisions, public.merge_window_event_gaps, public.merge_window_event_positions,
  public.merge_window_event_stream, public.merge_window_file_bootstrap_budget, public.merge_window_file_failures,
  public.merge_window_mergeable_attempts, public.merge_window_post_attempts,
  public.merge_window_readiness_check_runs, public.merge_window_reconcile_attempts, public.merge_window_repairs,
  public.merge_window_verdicts, public.new_issue_settings, public.outbox_kept_expiry_cursor,
  public.owner_lock_legacy_mark, public.podview_metric_refreshes, public.pull_request_closes,
  public.refs_one_source_seed_cursor, public.release_pass_receipts, public.server_build_announcements,
  public.server_process_mergeable_barriers, public.server_process_version_forms, public.suggestion_outcome_cursor,
  public.text_tree_builds
to dispatch_app;

grant usage, select, update on sequence
  public.check_run_post_attempts_id_seq, public.ci_loss_recovery_id_seq, public.ci_reconcile_passes_id_seq,
  public.github_rate_limits_revision, public.merge_group_cancel_events_id_seq, public.merge_window_event_gaps_id_seq,
  public.merge_window_post_attempts_id_seq, public.pull_request_closes_id_seq,
  public.server_build_announcements_seq_seq
to dispatch_app;

alter function public.embeddings_write_counts_append() security invoker;
alter function public.embeddings_write_counts_append() reset search_path;
grant execute on function public.embeddings_write_counts_append() to public;
delete from schema_migrations where version = 20261229095245;
