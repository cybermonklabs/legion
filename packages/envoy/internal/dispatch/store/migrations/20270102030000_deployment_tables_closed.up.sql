-- A request has no right on the tables that only the merge bot, the merge window and the intake of deliveries use, and that
-- their pages read with the tables' owner's rights. What a request's write or read still needs of them goes through
-- three functions, which run as that owner: two triggers that note a change for the merge window, and whether a pull
-- request's branch stands in its own repository. Nobody calls the two triggers' functions.
--
-- No table gets row security here, since that locks each of them against the merge bot, which writes them all the time.
alter function public.merge_window_design_gate_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_event_rows() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.merge_window_design_gate_rows(), public.merge_window_event_rows() from public;
alter function public.pull_request_head_in_repo(text, integer) security definer set search_path = pg_catalog, public, pg_temp;
revoke select, insert, update, delete on
  public.ci_merged_head_runs,
  public.merge_bot_build_journal,
  public.merge_bot_first_readiness,
  public.merge_bot_groups,
  public.merge_bot_merges,
  public.merge_bot_outcomes,
  public.merge_bot_pull_request_claims,
  public.merge_bot_queue_reads,
  public.merge_bot_run_causes,
  public.merge_bot_staging_cancels,
  public.merge_bot_staging_left,
  public.merge_bot_staging_pushes,
  public.merge_bot_stagings,
  public.merge_bot_target_report_chunks,
  public.merge_bot_tells,
  public.merge_bot_tree_checks,
  public.merge_window_code_owners,
  public.merge_window_current_file_lists,
  public.merge_window_events,
  public.merge_window_label_writes,
  public.merge_window_merge_groups,
  public.merge_window_repositories,
  public.pull_request_event_window_checks,
  public.pull_request_link_reads,
  public.pull_request_reviews,
  public.pull_request_serving_window_checks,
  public.pull_request_window_check_first_reads,
  public.pull_request_window_checks,
  public.pull_request_window_facts,
  public.pull_request_window_files,
  public.repo_projects
  from dispatch_app;
