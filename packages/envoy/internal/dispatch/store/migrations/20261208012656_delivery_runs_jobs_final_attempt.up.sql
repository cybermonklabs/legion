-- delivery_runs.jobs_final_attempt holds the attempt whose jobs were stored from a listing made
-- after that attempt ended, with every listed job finished. It is 0 where GitHub named no
-- attempt, since GitHub numbers attempts from 1, and null where no such listing was stored.
--
-- Only this release writes it. The previous release writes jobs_complete from a listing made
-- while the run ran, so jobs_complete cannot prove a final listing.
-- The nullable column has no default, so the add rewrites no stored row. The previous release
-- names its insert columns and never names this one, so it keeps working beside this release.
-- The migration holds ACCESS EXCLUSIVE on delivery_runs until its transaction commits.
--
-- CREATE OR REPLACE keeps the trigger bound to this function. A write that changes only
-- jobs_complete and jobs_final_attempt logs no change.
alter table delivery_runs add column jobs_final_attempt integer;

create or replace function delivery_runs_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['jobs_complete', 'jobs_final_attempt'];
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
