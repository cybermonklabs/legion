-- Merge records retain nullable issue and pull-request target keys during expansion.
alter table public.merge_bot_outcomes add column target_project_key text;
alter table public.merge_bot_pull_request_claims add column target_project_key text;
alter table public.merge_bot_staging_left add column target_project_key text;
alter table public.merge_bot_tells add column target_project_key text;
alter table public.merge_bot_tree_checks add column target_project_keys text[];
alter table public.merge_window_events add column target_project_key text;
alter table public.merge_window_label_writes add column target_project_key text;
alter table public.merge_window_stack_lending add column target_project_keys text[];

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

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (target_project_key) on public.merge_bot_outcomes to dispatch_reader;
        grant select (target_project_key) on public.merge_bot_pull_request_claims to dispatch_reader;
        grant select (target_project_key) on public.merge_bot_staging_left to dispatch_reader;
        grant select (target_project_key) on public.merge_bot_tells to dispatch_reader;
        grant select (target_project_keys) on public.merge_bot_tree_checks to dispatch_reader;
        grant select (target_project_key) on public.merge_window_events to dispatch_reader;
        grant select (target_project_key) on public.merge_window_label_writes to dispatch_reader;
        grant select (target_project_keys) on public.merge_window_stack_lending to dispatch_reader;
    end if;
end
$$;
