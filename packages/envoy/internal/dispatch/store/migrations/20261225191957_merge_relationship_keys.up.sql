-- Merge records take their repository's owner; a single-pull-request record also takes its target.
alter table public.merge_bot_groups add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_merges add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_queue_reads add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_run_causes add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_staging_cancels add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_staging_pushes add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_stagings add column project_key text, add column owner text, add column parties text[];
alter table public.merge_bot_outcomes add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.merge_bot_pull_request_claims add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.merge_bot_staging_left add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.merge_bot_tells add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.merge_bot_tree_checks add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];
alter table public.merge_window_code_owners add column project_key text, add column owner text, add column parties text[];
alter table public.merge_window_merge_groups add column project_key text, add column owner text, add column parties text[];
alter table public.merge_window_repositories add column project_key text, add column owner text, add column parties text[];
alter table public.merge_window_events add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.merge_window_label_writes add column project_key text, add column owner text, add column parties text[], add column target_project_key text;
alter table public.merge_window_stack_lending add column project_key text, add column owner text, add column parties text[], add column target_project_keys text[];

alter view public.merge_window_current_file_lists set (security_invoker = true);

alter function public.merge_window_event_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_design_gate_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_workflow_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_group_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.pull_request_moves_owe() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.ci_check_map_heads_owe() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.merge_window_event_rows(), public.merge_window_design_gate_rows(),
    public.merge_window_workflow_rows(), public.merge_window_group_rows(), public.pull_request_moves_owe(),
    public.ci_check_map_heads_owe() from public;
