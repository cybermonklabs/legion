-- Evidence a deploy uses to name its job and attempt.
--
-- delivery_run_jobs keeps one row per job name of a run, which a re-run's job replaces, so it cannot
-- say which attempt ran a production job that passed. A re-run of the failed jobs alone also lists
-- each job it kept from an earlier attempt under its own attempt, with a new id and the earlier
-- attempt's times
-- (docs/solutions/github-api/a-re-run-attempt-lists-the-jobs-it-kept-under-new-ids-with-old-step-times-so-tell-them-by-run-started-at-INFRA-388.md).
--
--   delivery_run_attempts
--                      when an attempt of a run started: GitHub's run_started_at from an answer that
--                      names the attempt once it runs or has completed (delivery.UpsertRun), or from
--                      the read of that attempt alone (delivery.RecordAttemptRead). An answer for a
--                      requested or queued attempt can carry the start of the attempt before it, so
--                      it records none. An answer that names another start than the row's marks it
--                      conflicted, which reads as no start, until the read of the attempt alone
--                      answers; read_at is when that read was answered, and it is made once.
--   delivery_job_observations
--                      each job of a deploy run as a GitHub listing named it (delivery.UpsertRunJobs),
--                      keyed by GitHub's id of the job, or where a listing names none by its listing
--                      attempt, name and start: a job a re-run kept is listed again under a new id,
--                      and is an observation of its own. listing_attempt is the attempt the listing
--                      was of, the latest the job can have run in; head_sha the commit GitHub names
--                      on the job; steps maps each step a listing named to its conclusion, null while
--                      it had none, and steps_listed is whether a listing named every step of the
--                      job, so that a step the map lacks is absent rather than not read. A finished
--                      observation's facts and step conclusions never change, but to fill one it lacked.
--   delivery_run_jobs.attempts_listed_started_at, delivery_run_jobs.attempts_listed_completed_at
--                      the row's start and completion when the reconcile last read the listing of every
--                      attempt's jobs for it (delivery.Reconcile.RepairDeployProvenance), a passing
--                      production job row that no observation naming its listing's attempt matches, as
--                      the release before this one writes it. The row is listed once as it stands:
--                      while both equal the row's own start and completion, it is not listed again.
--                      A write that changes the row's start or completion, by this release or the one
--                      before, leaves them, so the row is listed again. A write of the two alone logs
--                      no delivery change (20270101032304_delivery_run_jobs_listing_marks).
--   delivery_settings.deploys_decided_through
--                      the latest job completion the database held when this migration ran, which it
--                      fills on the settings row and, where there is history, sets as the column's
--                      default, for a settings row inserted later: a deploy run's completion at or
--                      before it is history the release before decided, which creates and moves no
--                      deploy (delivery.RecordProductionDeploys). PutSettings names no such column, so
--                      it keeps it.
--   deploys.source_job_observation
--                      the observation a delivery deploy was recorded from, null on a deploy recorded
--                      before this migration or by the release before it, which leaves it as it was
--                      where it moves a deploy: so it is trusted only while that observation's commit
--                      and completion are the deploy's.
--
-- The release before this one neither reads nor writes any of them. The two tables are new, and
-- adding the nullable columns with no default writes the catalog alone; the fill writes the one
-- settings row. The release before writes delivery_run_jobs and delivery_settings by naming their
-- columns, so it keeps the new ones.
--
-- The read role dispatch_reader reads only the columns a migration grants it
-- (20261224052013_dispatch_reader_columns.up.sql). None of these columns holds a credential, a key,
-- a token or its hash, so each is granted here. This migration is numbered after that one, so in a
-- fresh database its grants come after that migration's revoke.

create table delivery_run_attempts (
  repo text not null,
  run_id bigint not null,
  -- GitHub's run_attempt is an API integer counter, held in an integer as delivery_runs.run_attempt is.
  -- squawk-ignore prefer-bigint-over-int
  attempt integer not null,
  started_at timestamptz,
  conflicted boolean not null default false,
  read_at timestamptz,
  primary key (repo, run_id, attempt),
  foreign key (repo, run_id) references delivery_runs (repo, run_id) on delete cascade
);

create table delivery_job_observations (
  id bigint generated always as identity primary key,
  repo text not null,
  run_id bigint not null,
  name text not null,
  github_job_id bigint,
  -- squawk-ignore prefer-bigint-over-int
  listing_attempt integer,
  head_sha text,
  started_at timestamptz,
  completed_at timestamptz,
  conclusion text,
  steps jsonb not null default '{}',
  steps_listed boolean not null default false,
  foreign key (repo, run_id) references delivery_runs (repo, run_id) on delete cascade
);

create unique index delivery_job_observations_numbered on delivery_job_observations (repo, run_id, name, github_job_id);

create unique index delivery_job_observations_unnumbered on delivery_job_observations (repo, run_id, name, listing_attempt, started_at)
  nulls not distinct where github_job_id is null;

alter table delivery_run_jobs
  add column attempts_listed_started_at timestamptz,
  add column attempts_listed_completed_at timestamptz;

alter table delivery_settings add column deploys_decided_through timestamptz;

-- The fill computes the cutoff once. It sets it on the settings row, and, where there is history,
-- as the column's default, so a settings row that either release inserts later holds it too.
do $$
declare
  decided constant timestamptz := greatest(
    (select max(d.run_completed_at) from deploys d where d.source = 'delivery_run'),
    (select max(j.completed_at) from delivery_run_jobs j
      join delivery_runs r on r.repo = j.repo and r.run_id = j.run_id
      where r.kind = 'deploy'));
begin
  update delivery_settings set deploys_decided_through = decided where singleton;
  if decided is not null then
    execute format('alter table delivery_settings alter column deploys_decided_through set default %L::timestamptz', decided);
  end if;
end
$$;

alter table deploys add column source_job_observation bigint;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (attempt, conflicted, read_at, repo, run_id, started_at)
    on public.delivery_run_attempts to dispatch_reader;
  grant select (completed_at, conclusion, github_job_id, head_sha, id, listing_attempt, name, repo,
    run_id, started_at, steps, steps_listed) on public.delivery_job_observations to dispatch_reader;
  grant select (attempts_listed_completed_at, attempts_listed_started_at)
    on public.delivery_run_jobs to dispatch_reader;
  grant select (deploys_decided_through) on public.delivery_settings to dispatch_reader;
  grant select (source_job_observation) on public.deploys to dispatch_reader;
end
$$;
