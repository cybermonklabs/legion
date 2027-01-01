-- Run only when no serving build reads jobs_final_attempt_verified.
-- Deleting the version and removing the workflow proof are one operation.
do $down$
begin
  drop trigger delivery_runs_workflow_changed on delivery_runs;
  drop trigger delivery_runs_jobs_written on delivery_runs;
  drop function delivery_runs_invalidate_workflow_job_proof();
  alter table delivery_runs drop column jobs_final_attempt_verified;

  -- The body is the one that 20261229080701_delivery_relationships.up.sql stored, byte for byte,
  -- so the function that stood before the up file comes back with its owner's rights.
  create or replace function delivery_runs_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $fn$
declare
    ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties', 'source_rule_required', 'words_unread'];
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
end $fn$;

  delete from schema_migrations where version = 20261230092216;
end $down$;
