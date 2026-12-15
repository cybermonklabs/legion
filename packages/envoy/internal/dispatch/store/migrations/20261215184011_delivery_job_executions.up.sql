-- 20261215184011_delivery_job_executions.up.sql — the evidence a deploy names its attempt from.
--
-- delivery_run_jobs holds one row per job name of a run, which a re-run's job replaces, so it cannot
-- say which attempt ran a production job that passed, and a later attempt's row can hide an earlier
-- attempt's pass. A re-run of the failed jobs alone also lists each job it kept from an earlier
-- attempt under its own attempt, with the earlier attempt's times
-- (docs/solutions/github-api/a-re-run-attempt-lists-the-jobs-it-kept-under-new-ids-with-old-step-times-so-tell-them-by-run-started-at-INFRA-388.md).
--
--   delivery_run_attempts
--                      when each attempt of a run started, GitHub's run_started_at, as each read
--                      of the run names it (delivery.UpsertRun). A row is never removed, and a
--                      later write only moves its start later.
--   delivery_job_executions
--                      each job of a deploy run that started, keyed by its start: a kept job keeps
--                      its start, so every listing of one execution writes one row. listing_attempt
--                      is the lowest attempt whose listing named it (delivery.UpsertRunJobs), null
--                      where only a write that names no attempt stored it. apply_step_conclusions
--                      maps each apply step a listing of it was read for (delivery.RunJobs) to that
--                      step's conclusion, null where the job lists no such step or the step has not
--                      concluded: a listing adds the step its rule names, so a listing read under
--                      an older rule hides no step's conclusion that another listing found. A
--                      listing of the running job adds a step only once it has concluded: a null it
--                      read is no fact, as the step can conclude after it. A row is never removed, a
--                      finished row's facts and the step conclusions it holds never change, and
--                      listing_attempt only goes down.
--
-- The attempt that ran an execution follows from the two (delivery.productionDeployCandidatesQuery),
-- whatever order the writes landed in, and a deploy names the latest attempt that ran a passing
-- production execution, by the production rule current when it is recorded
-- (delivery.RecordProductionDeploys).
--
-- delivery_run_jobs_attempt_evidence writes an execution for every insert and update of a deploy
-- run's job row, so the release before this one, a seed and any other writer of job rows leave the
-- evidence too, with no attempt. It sorts before delivery_run_jobs_changed, so a jobs write still
-- takes the change log's lock last. The backfill copies each stored deploy run's started job and
-- each run's known attempt, and skips rows already present, so a second run of it writes nothing.
-- The release before this one neither reads nor writes either table.
--
-- Both tables are new. Creating the trigger, before the backfill, takes SHARE ROW EXCLUSIVE on
-- delivery_run_jobs, which waits for the table's open writers and holds new ones until the migration
-- commits, so no job row is written between the trigger and the backfill's read.

create table delivery_run_attempts (
  repo text not null,
  run_id bigint not null,
  -- GitHub's run_attempt is an API integer counter, held in an integer as delivery_runs.run_attempt is.
  -- squawk-ignore prefer-bigint-over-int
  attempt integer not null,
  started_at timestamptz not null,
  primary key (repo, run_id, attempt),
  foreign key (repo, run_id) references delivery_runs (repo, run_id) on delete cascade
);

create table delivery_job_executions (
  repo text not null,
  run_id bigint not null,
  name text not null,
  started_at timestamptz not null,
  -- squawk-ignore prefer-bigint-over-int
  listing_attempt integer,
  completed_at timestamptz,
  conclusion text,
  apply_step_conclusions jsonb not null,
  primary key (repo, run_id, name, started_at),
  foreign key (repo, run_id) references delivery_runs (repo, run_id) on delete cascade
);

-- The one write of an execution, which the trigger and delivery.UpsertRunJobs both call.
create function delivery_job_execution_write(
  p_repo text, p_run_id bigint, p_name text, p_attempt integer, p_started timestamptz, p_completed timestamptz,
  p_conclusion text, p_apply_step text, p_apply_step_conclusion text
) returns void language sql as $$
  insert into delivery_job_executions as e (repo, run_id, name, started_at, listing_attempt, completed_at, conclusion,
    apply_step_conclusions)
  select p_repo, p_run_id, p_name, p_started, p_attempt, p_completed, p_conclusion,
    case when p_apply_step is null or (p_apply_step_conclusion is null and p_completed is null) then '{}'::jsonb
      else jsonb_build_object(p_apply_step, p_apply_step_conclusion) end
  where p_started is not null
    and exists (select 1 from delivery_runs r where r.repo = p_repo and r.run_id = p_run_id and r.kind = 'deploy')
  on conflict (repo, run_id, name, started_at) do update set
    listing_attempt = least(e.listing_attempt, excluded.listing_attempt),
    completed_at = coalesce(e.completed_at, excluded.completed_at),
    conclusion = case when e.completed_at is null then excluded.conclusion else e.conclusion end,
    apply_step_conclusions = case when e.completed_at is null then e.apply_step_conclusions || excluded.apply_step_conclusions
      else excluded.apply_step_conclusions || e.apply_step_conclusions end
$$;

create function delivery_run_jobs_attempt_evidence() returns trigger language plpgsql as $$
begin
  perform delivery_job_execution_write(new.repo, new.run_id, new.name, null, new.started_at, new.completed_at,
    new.conclusion, new.apply_step, new.apply_step_conclusion);
  return null;
end $$;

create trigger delivery_run_jobs_attempt_evidence after insert or update on delivery_run_jobs
  for each row execute function delivery_run_jobs_attempt_evidence();

insert into delivery_run_attempts (repo, run_id, attempt, started_at)
select repo, run_id, run_attempt, started_at from delivery_runs where run_attempt is not null
on conflict do nothing;

insert into delivery_job_executions (repo, run_id, name, started_at, completed_at, conclusion, apply_step_conclusions)
select j.repo, j.run_id, j.name, j.started_at, j.completed_at, j.conclusion,
  case when j.apply_step is null or (j.apply_step_conclusion is null and j.completed_at is null) then '{}'::jsonb
    else jsonb_build_object(j.apply_step, j.apply_step_conclusion) end
from delivery_run_jobs j join delivery_runs r on r.repo = j.repo and r.run_id = j.run_id
where r.kind = 'deploy' and j.started_at is not null
on conflict do nothing;
