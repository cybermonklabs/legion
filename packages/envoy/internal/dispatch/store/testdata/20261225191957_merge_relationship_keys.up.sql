-- Merge records take their repository's owner; a single-pull-request record also takes its target.
alter table public.merge_bot_groups add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_merges add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_queue_reads add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_run_causes add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_staging_cancels add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_staging_pushes add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_stagings add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_bot_outcomes add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_key text;
alter table public.merge_bot_pull_request_claims add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_key text;
alter table public.merge_bot_staging_left add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_key text;
alter table public.merge_bot_tells add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_key text;
alter table public.merge_bot_tree_checks add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_keys text[];
alter table public.merge_window_code_owners add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_window_merge_groups add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_window_repositories add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[];
alter table public.merge_window_events add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_key text;
alter table public.merge_window_label_writes add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_key text;
alter table public.merge_window_stack_lending add column if not exists project_key text, add column if not exists owner text, add column if not exists parties text[], add column if not exists target_project_keys text[];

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
        grant select (project_key, owner, parties) on public.merge_bot_groups to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_bot_merges to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_bot_queue_reads to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_bot_run_causes to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_bot_staging_cancels to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_bot_staging_pushes to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_bot_stagings to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.merge_bot_outcomes to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.merge_bot_pull_request_claims to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.merge_bot_staging_left to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.merge_bot_tells to dispatch_reader;
        grant select (project_key, owner, parties, target_project_keys) on public.merge_bot_tree_checks to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_window_code_owners to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_window_merge_groups to dispatch_reader;
        grant select (project_key, owner, parties) on public.merge_window_repositories to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.merge_window_events to dispatch_reader;
        grant select (project_key, owner, parties, target_project_key) on public.merge_window_label_writes to dispatch_reader;
        grant select (project_key, owner, parties, target_project_keys) on public.merge_window_stack_lending to dispatch_reader;
    end if;
end
$$;
