-- Workflow replay requires a terminal listing checked for jobs of another attempt.
-- Existing final stamps still drive reconcile skips but give workflow replay no proof.
-- Old jobs writers always assign jobs_unfetchable_reason, including when it is already null.
set local lock_timeout = '3s';

alter table delivery_runs add column jobs_final_attempt_verified boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("jobs_final_attempt_verified") on "public"."delivery_runs" to dispatch_reader;
  end if;
end
$$;

create function delivery_runs_invalidate_workflow_job_proof() returns trigger language plpgsql as $$
begin
  new.jobs_final_attempt_verified := null;
  return new;
end $$;

revoke execute on function delivery_runs_invalidate_workflow_job_proof() from public;

create trigger delivery_runs_jobs_written before update of jobs_unfetchable_reason on delivery_runs
  for each row when (old.jobs_final_attempt_verified is true)
  execute function delivery_runs_invalidate_workflow_job_proof();

create trigger delivery_runs_workflow_changed before update of run_attempt, kind on delivery_runs
  for each row when (old.jobs_final_attempt_verified is true and
    (old.run_attempt is distinct from new.run_attempt or old.kind is distinct from new.kind))
  execute function delivery_runs_invalidate_workflow_job_proof();

create or replace function delivery_runs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread',
        'jobs_final_attempt_verified'];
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
