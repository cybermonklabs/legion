-- Repository records retain complete target arrays and copied protection beside their legacy scalar columns.
-- Protection-only changes do not append delivery changes or advance pull-request check versions.
set local lock_timeout = '500ms';

alter table public.ci_check_runs add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.ci_check_suites add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.ci_commit_statuses add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.ci_merged_head_runs add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.ci_workflow_jobs add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.ci_workflow_runs add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.delivery_changes add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.delivery_pull_requests add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.delivery_run_jobs add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.delivery_run_warnings add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.delivery_runs add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.deploys add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_bot_outcomes add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_bot_pull_request_claims add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_bot_staging_left add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_bot_tells add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_bot_tree_checks add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_window_events add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_window_label_writes add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.merge_window_stack_lending add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_attribution_moves add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_event_window_checks add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_former_heads add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_heads add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_link_reads add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_reads_owed add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_reviews add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_window_checks add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_window_facts add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];
alter table public.pull_request_window_files add column target_project_keys text[], add column target_owner_required boolean, add column target_parties text[], add column copied_project_keys text[], add column copied_owner_required boolean, add column copied_parties text[];

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_check_runs to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_check_suites to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_commit_statuses to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_merged_head_runs to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_workflow_jobs to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.ci_workflow_runs to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_changes to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_pull_requests to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_run_jobs to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_run_warnings to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.delivery_runs to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.deploys to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_bot_outcomes to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_bot_pull_request_claims to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_bot_staging_left to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_bot_tells to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_bot_tree_checks to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_window_events to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_window_label_writes to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.merge_window_stack_lending to dispatch_reader;
        grant select (target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_attribution_moves to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_event_window_checks to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_former_heads to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_heads to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_link_reads to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_reads_owed to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_reviews to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_window_checks to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_window_facts to dispatch_reader;
        grant select (target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on public.pull_request_window_files to dispatch_reader;
    end if;
end
$$;

create or replace function delivery_pull_requests_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
        'attribution_gone_since', 'attribution_retry_after', 'deploy_id', 'deploy_merge_sha', 'deploy_attributed_at',
        'project_key', 'owner', 'parties', 'target_project_key', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
    end if;
    return null;
end $$;

create or replace function delivery_runs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest',
        'project_key', 'owner', 'parties', 'target_project_key', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text, null, greatest(new.head_commit_at, new.started_at));
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('run', old.kind, old.repo, old.run_id::text, greatest(old.head_commit_at, old.started_at), null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('run', new.kind, new.repo, new.run_id::text,
            greatest(old.head_commit_at, old.started_at), greatest(new.head_commit_at, new.started_at));
    end if;
    return null;
end $$;

create or replace function delivery_run_jobs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_key', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties'];
    r record;
    v_kind text;
    v_t timestamptz;
begin
    if tg_op = 'DELETE' then r := old; else r := new; end if;
    if tg_op = 'UPDATE' and (to_jsonb(old) - ignored) is not distinct from (to_jsonb(new) - ignored) then
        return null;
    end if;
    select kind, greatest(head_commit_at, started_at) into v_kind, v_t
    from delivery_runs where repo = r.repo and run_id = r.run_id;
    perform delivery_change_log('run_job', v_kind, r.repo, r.run_id::text, v_t, v_t);
    return null;
end $$;

revoke all on function public.delivery_pull_requests_changed() from public;
revoke all on function public.delivery_runs_changed() from public;
revoke all on function public.delivery_run_jobs_changed() from public;

-- A write that sets a column of the checks takes a new version even where every value stays. A row whose values
-- alone are compared cannot tell that write from the ones that set the protection columns, so the columns that a
-- statement sets decide.
create or replace trigger pull_request_window_checks_version
    before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version
    on public.pull_request_window_checks for each row execute function public.pull_request_window_checks_version();
create or replace trigger pull_request_event_window_checks_version
    before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version
    on public.pull_request_event_window_checks for each row execute function public.pull_request_window_checks_version();
