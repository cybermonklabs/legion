-- The rollback an operator runs by hand, with no process of this release serving. It puts back
-- delivery_runs_changed() as 20261223215101 left it; run it only while this migration is the newest
-- one applied.
create or replace function delivery_runs_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest'];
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
alter table delivery_runs drop column workflow_path, drop column jobs_unfetchable_attempt, drop column jobs_unfetchable_attempt_at;
