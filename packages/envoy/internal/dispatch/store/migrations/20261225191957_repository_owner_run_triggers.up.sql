-- These trigger functions run as the tables' owner, because a caller that may write a row need not be able to write the
-- rows that follow from it. The change log ignores a write of protection columns alone.
alter function public.merge_window_event_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_design_gate_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_workflow_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.merge_window_group_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.pull_request_moves_owe() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.ci_check_map_heads_owe() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.merge_window_event_rows(), public.merge_window_design_gate_rows(),
    public.merge_window_workflow_rows(), public.merge_window_group_rows(), public.pull_request_moves_owe(),
    public.ci_check_map_heads_owe() from public;

create or replace function delivery_pull_requests_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
        'attribution_gone_since', 'attribution_retry_after', 'deploy_id', 'deploy_merge_sha', 'deploy_attributed_at',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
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
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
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
    ignored constant text[] := array['project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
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

revoke all on function public.delivery_pull_requests_changed(),
    public.delivery_runs_changed(),
    public.delivery_run_jobs_changed()
from public, dispatch_app, dispatch_row_limited;

