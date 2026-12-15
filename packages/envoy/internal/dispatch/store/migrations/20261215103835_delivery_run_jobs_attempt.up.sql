-- 20261215103835_delivery_run_jobs_attempt.up.sql — the attempt each stored job ran in.
--
-- delivery_run_jobs keys a job by its run and its name, and a re-run runs a job of the same name
-- again. run_attempt is GitHub's run_attempt of the job the row holds, as the listing or the
-- delivery that wrote it names it (delivery.RunJobs); it is null on a row stored before this
-- column, and where GitHub named none. A write (delivery.upsertRunJobs, delivery.replacesJob)
-- replaces a row of an earlier attempt whether either job finished, so a re-run's started job
-- shows in place of the earlier attempt's finished one; never replaces a row of a later attempt,
-- so a listing of an earlier attempt that lands after a later one moves nothing back; and within
-- one attempt, or where either names none, never replaces a finished job by an unfinished one.
-- No read of the jobs selects the column (delivery.JobColumns), so delivery_run_jobs_named still
-- answers them by an index-only scan.
--
-- Adding a nullable column with no default writes the catalog alone, so it holds the table's ACCESS
-- EXCLUSIVE lock for milliseconds and rewrites no row. The release before this one names the
-- columns it writes and never this one: a row it inserts holds null, which this release orders as
-- it did, and a row it updates keeps the attempt it held.
--
-- The change trigger is restated to ignore the column, as the runs' trigger ignores jobs_complete:
-- the attempt changes nothing a reader of the run shows, so a write that only fills it logs no
-- change.
alter table delivery_run_jobs add column run_attempt integer;

create or replace function delivery_run_jobs_changed() returns trigger language plpgsql as $$
declare
  r record;
  v_kind text;
  v_t timestamptz;
begin
  if tg_op = 'DELETE' then r := old; else r := new; end if;
  if tg_op = 'UPDATE' and (to_jsonb(old) - 'run_attempt') is not distinct from (to_jsonb(new) - 'run_attempt') then
    return null;
  end if;
  select kind, greatest(head_commit_at, started_at) into v_kind, v_t
    from delivery_runs where repo = r.repo and run_id = r.run_id;
  perform delivery_change_log('run_job', v_kind, r.repo, r.run_id::text, v_t, v_t);
  return null;
end $$;
