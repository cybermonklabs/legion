-- 20261215220538_delivery_runs_jobs_final_listing.up.sql — the proof that a run's stored jobs are
-- the whole listing of one ended attempt.
--
-- A reconcile pass, and the runs backfill, read a concluded run's jobs again only where no such
-- proof stands (delivery.ListRunIDsSkippingJobs). jobs_final_attempt is the attempt whose listing
-- proved it: made after GitHub reported that attempt ended, whole (every page named one total and
-- the pages held that many jobs), each job named once, every job finished and run in that attempt,
-- as GitHub names on each job. jobs_final_digest is the digest of the run's delivery_run_jobs rows
-- as that listing's write left them, recorded in the write's transaction (delivery.upsertRunJobs,
-- delivery.runJobsDigest) only where those rows are exactly the jobs the listing names. A write
-- that kept a row the listing did not name proves nothing: no write deletes a job row, and a job
-- stored with a completion time keeps it where a later listing names that job with none, as one
-- skipped may be. jobs_final_rule is the part of the production
-- rule the rows were made under (delivery.jobsRule: the apply step and the jobs it is recorded on),
-- since a row records the apply step's conclusion only under the rule it was read with. All three
-- are null until such a listing is stored. A pass reuses the stored jobs only while GitHub lists
-- the run at that attempt, the stored run names it too, the job rows still have that digest and the
-- settings name the same rule, so a later write of a job row, or a change of the rule, has them
-- read again.
--
-- jobs_complete proves none of this: the release before this one writes it from a listing made
-- while the run ran, whose jobs may all have finished before GitHub created the rest.
--
-- Adding nullable columns with no default writes the catalog alone, so it holds the table's ACCESS
-- EXCLUSIVE lock for milliseconds and rewrites no row. The release before this one names the
-- columns it writes and never these, so it serves beside this one unchanged; a job row it writes
-- leaves the recorded digest unmatched.
--
-- The change trigger is restated with the three columns among those it ignores, as it ignores
-- jobs_complete: recording the proof changes nothing a reader of the run shows.
alter table delivery_runs
  -- jobs_final_attempt is compared with run_attempt, which is integer (20261125125702), as is
  -- GitHub's run_attempt (https://docs.github.com/en/rest/actions/workflow-runs#get-a-workflow-run).
  -- squawk-ignore prefer-bigint-over-int
  add column jobs_final_attempt integer,
  add column jobs_final_digest bytea,
  add column jobs_final_rule text;

create or replace function delivery_runs_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest', 'jobs_final_rule'];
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
