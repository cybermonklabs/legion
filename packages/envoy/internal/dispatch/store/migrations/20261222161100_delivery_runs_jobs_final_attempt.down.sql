-- The rollback an operator runs by hand, with no process of this release serving. The previous
-- release reads none of what this drops. This loses the proof of each stored final listing.
-- It puts back delivery_runs_changed() byte for byte as 0100_delivery_changes created it, so the
-- schema it leaves is the one that stood before the up file. Run it only while this migration is
-- the newest one applied: it puts that body back over any later migration's replacement of the
-- function. CREATE OR REPLACE keeps the trigger bound to it.
-- It drops both proof columns and deletes the migration's version row, so the next boot of a
-- release that carries it applies it again. It is one statement, so the function, the drop and the
-- delete are one transaction however it is run: run by psql with autocommit, a failure leaves the
-- function, both columns and the version row as they were.

do $$
begin
	create or replace function delivery_runs_changed() returns trigger language plpgsql as $fn$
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
end $fn$;
	alter table delivery_runs drop column jobs_final_attempt, drop column jobs_final_digest;
	delete from schema_migrations where version = 20261222161100;
end $$;
