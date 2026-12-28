-- delivery_runs.workflow_path is the path of the workflow file the run is of (.github/workflows/
-- <file>), as GitHub's read or listing of the run names it; every run write of this release sets
-- it, and a write that names none keeps the stored one. It is null on a row stored before this
-- release and on one the previous release inserts, whose updates never name it. A run's workflow
-- never changes, so a stored path cannot be stale, and a null only means the path is not known.
--
-- delivery_runs.jobs_unfetchable_attempt is the attempt whose numbered jobs listing GitHub answered
-- with a 404, or for which the App was not installed, as this release's mark records it with
-- jobs_unfetchable_at and jobs_unfetchable_reason (0 for a run GitHub names no attempt of), and
-- jobs_unfetchable_attempt_at is the jobs_unfetchable_at that mark wrote. The mark is written only
-- where the stored attempt is that attempt and no job row of the run is stored, and this release's
-- jobs write clears the four columns. The five-minute listing skips the jobs of a run for its mark
-- only where the listed attempt is the stored one and the mark's, and the two times are equal
-- (delivery.ListRunIDsSkippingJobs). The previous release never names these two columns; its mark
-- and its jobs write each change jobs_unfetchable_at, so after either the times differ and the jobs
-- are read again, and its own mark, which names no attempt, never skips: a stale value here causes
-- a read, never a skip.
--
-- The nullable columns have no default, so the add rewrites no stored row and holds ACCESS
-- EXCLUSIVE on delivery_runs for the catalog write alone. GitHub's run_attempt is a small API
-- counter, stored as delivery_runs.run_attempt is (integer).
-- squawk-ignore prefer-bigint-over-int
alter table delivery_runs add column workflow_path text, add column jobs_unfetchable_attempt integer,
  add column jobs_unfetchable_attempt_at timestamptz;

-- CREATE OR REPLACE keeps the trigger bound to this function. A write that changes only
-- jobs_complete, the final jobs proof, the workflow path or the attempt of the jobs-unfetchable
-- mark and its time, which no view of the delivery timeline shows, logs no change, as
-- 20261223215101 made it for the proof's first two columns.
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

-- The read role dispatch_reader reads each column this migration adds. None holds a key, a token
-- or a hash.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (jobs_unfetchable_attempt, jobs_unfetchable_attempt_at, workflow_path)
    on public.delivery_runs to dispatch_reader;
end
$$;
