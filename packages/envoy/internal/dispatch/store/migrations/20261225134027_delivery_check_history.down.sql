-- The rollback an operator runs by hand, with no process of this release serving; run it only
-- while this migration is the newest one applied. It puts back delivery_runs_changed() as
-- 20261225063150 left it. It loses the history ranges and the order columns, so the release before
-- this one writes the rows as it did before this migration.
drop trigger delivery_runs_keep_newer_check_run on delivery_runs;
drop function delivery_runs_keep_newer_check_run();
create or replace function delivery_runs_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest', 'workflow_path',
    'jobs_unfetchable_attempt', 'jobs_unfetchable_attempt_at'];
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
alter table delivery_runs drop column run_status, drop column run_updated_at;
drop table delivery_check_history;
