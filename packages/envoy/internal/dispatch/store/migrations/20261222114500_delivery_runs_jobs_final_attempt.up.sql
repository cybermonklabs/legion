-- delivery_runs.jobs_final_attempt and delivery_runs.jobs_final_digest are the proof that a run's
-- stored jobs come from a listing made after an attempt ended, with every listed job finished.
-- jobs_final_attempt holds that attempt. It is 0 where GitHub named no attempt, since GitHub
-- numbers attempts from 1. jobs_final_digest holds the digest of the run's delivery_run_jobs rows
-- as that listing's write left them, recorded in the write's transaction (delivery.UpsertRunJobs,
-- delivery.runJobsDigest). Both are null where no such listing was stored, and no stored row is
-- backfilled, so the first passes after the deploy read each completed run's jobs once more. The
-- reconcile skips a run's jobs only while the attempt is the one listed and the digest of the job
-- rows stored then equals the recorded one, so a later write that changes a job row has the jobs
-- read again.
--
-- Only this release writes them. The previous release writes jobs_complete from a listing made
-- while the run ran, so jobs_complete cannot prove a final listing. Nor can jobs_complete_attempt
-- (20261216202029): every jobs write of the row's attempt records it, a listing made while the run
-- ran among them, and it holds no digest, so a later write that changes the job rows leaves it
-- standing. The previous release's jobs write leaves both new columns as they are, and a job row
-- it changes no longer matches the recorded digest.
-- The nullable columns have no default, so the add rewrites no stored row. The previous release
-- names its insert columns and never names these, so it keeps working beside this release.
-- The migration holds ACCESS EXCLUSIVE on delivery_runs until its transaction commits.
-- GitHub's run_attempt is a small API counter, stored as delivery_runs.run_attempt is (integer).
-- squawk-ignore prefer-bigint-over-int
alter table delivery_runs add column jobs_final_attempt integer, add column jobs_final_digest bytea;

-- CREATE OR REPLACE keeps the trigger bound to this function. A write that changes only
-- jobs_complete, jobs_final_attempt and jobs_final_digest logs no change.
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
