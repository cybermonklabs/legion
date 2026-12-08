-- The rollback an operator runs by hand, with no process of this release serving. The previous
-- release reads none of what this drops. This loses the proof of each stored final listing.
-- The last statement deletes the migration's version row, so the next boot of a release that
-- carries it applies it again.
create or replace function delivery_runs_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['jobs_complete'];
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

alter table delivery_runs drop column jobs_final_attempt;
delete from schema_migrations where version = 20261208012656;
