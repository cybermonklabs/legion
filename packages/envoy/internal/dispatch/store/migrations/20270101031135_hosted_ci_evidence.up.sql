-- Hosted CI evidence (INFRA-3663, decision v2): what a GitHub-hosted job on a protected branch reads
-- from Dispatch in place of GitHub's API. The facts come from the CI copy lane (the durable
-- dispatch-ci on ENVOY_CI_COPIES and cievents' handlers), which already keeps ci_workflow_runs and
-- ci_workflow_jobs for every repository. This migration adds what the facts need there, and the
-- tables of the shared census (the two that INFRA-10496 accepted for this change).
--
-- ci_workflow_runs.attempt_started_at is an attempt's own start, null while the lane does not know
-- it. run_started_at keeps the first start a message of the attempt named, which for a re-run can be
-- the earlier attempt's. The lane sets attempt_started_at only from a stream message of the attempt:
-- for attempt 1 its run_started_at, and for a later attempt a run_started_at strictly after the
-- stored start of the attempt before, which cannot be that attempt's. It keeps the earliest such
-- start.
--
-- ci_workflow_runs.conflict and ci_workflow_jobs.conflict say that two completed messages of the same
-- attempt (of the same job) named different conclusions. Only the lane sets them, and nothing clears
-- a run's; a job's is cleared with the rest of its state when a newer attempt takes the row.
--
-- ci_event_positions.coverage_since and coverage_commit_at are the coverage of the copy lane's row
-- (dispatch-ci-copies): the time from which this release applied every message, and the
-- last_commit_at that this release wrote with its last move of the position. Each release, this one
-- and every one before it, sets last_commit_at when it applies a batch or moves the position to a new
-- stream; only this release sets coverage_commit_at with it. So the coverage holds while the two are
-- equal. Once a release before this one applies copies (it may skip a left-out body or a conflict),
-- the two differ: the facts read no coverage, and this release starts the coverage again at its next
-- apply.
--
-- ci_event_parked gains the reason body_omitted: a workflow_run or workflow_job copy whose body the
-- listener left out. The lane still applies such a marker (so its receipt is covered, as before) and
-- records the row, which counts as a hole in the coverage of the repository the marker names. The
-- replayer reads only no_handler and lock_conflict rows, so it neither replays nor deletes these, in
-- this release or an older one. The check is replaced in one statement, as
-- 20261227192552_ci_event_parked_lock_conflict.up.sql replaces it: it is wider than the one it
-- replaces, so every stored row meets it and no validation is needed.
-- ci_event_parked_copy_holes serves the facts' hole test, which reads the parked copies of runs and
-- jobs published since an attempt began.
--
-- The plain adds with a constant default, or none, rewrite no row. The four tables are locked at once
-- or not at all, so no reader waits behind a queued lock; after a refusal the runner tries again (see
-- 20261231073900_agent_token_revoked_by.up.sql). An image rollback leaves the columns and the check
-- in place: the release before reads neither column, and writes no body_omitted row.
--
-- hosted_ci_census_requests and hosted_ci_censuses hold the shared census of a workflow's
-- dispatched runs: a hosted job registers a request for a scope (repository, workflow, branch,
-- event); the first read of an unbound request elects it producer of a new census, binding every
-- unbound request of the scope registered in the two minutes before, in one transaction; the
-- producer publishes the receipt once, before the census's deadline. A request's census_id never
-- changes once it is set. No release before this one reads or writes these tables.
set local lock_timeout = '500ms';
lock table ci_workflow_runs, ci_workflow_jobs, ci_event_positions, ci_event_parked in access exclusive mode nowait;

alter table ci_workflow_runs
  add column attempt_started_at timestamptz,
  add column conflict boolean not null default false;

alter table ci_workflow_jobs
  add column conflict boolean not null default false;

alter table ci_event_positions
  add column coverage_since timestamptz,
  add column coverage_commit_at timestamptz;

alter table ci_event_parked
  -- squawk-ignore ban-drop-constraint
  drop constraint ci_event_parked_reason_check,
  add constraint ci_event_parked_reason_check
    check (reason in ('undecodable', 'no_handler', 'poison', 'lock_conflict', 'body_omitted')) not valid;

-- squawk-ignore require-concurrent-index-creation
create index ci_event_parked_copy_holes on ci_event_parked (published_at)
  where kind in ('workflow_run', 'workflow_job');

create table hosted_ci_censuses (
  id text primary key,
  repo text not null,
  workflow text not null,
  branch text not null,
  event text not null,
  producer_request_id text not null,
  created_at timestamptz not null,
  deadline_at timestamptz not null,
  receipt jsonb,
  receipt_sha256 text,
  published_at timestamptz,
  check ((receipt is null) = (receipt_sha256 is null) and (receipt is null) = (published_at is null))
);

create index hosted_ci_censuses_scope on hosted_ci_censuses (repo, workflow, branch, event, deadline_at);

create table hosted_ci_census_requests (
  id text primary key,
  repo text not null,
  workflow text not null,
  branch text not null,
  event text not null,
  grant_name text not null,
  principal text not null default '',
  caller_repository_id text not null,
  caller_run_id text not null,
  caller_run_attempt text not null,
  registered_at timestamptz not null,
  census_id text references hosted_ci_censuses (id)
);

create index hosted_ci_census_requests_unbound on hosted_ci_census_requests (repo, workflow, branch, event, registered_at)
  where census_id is null;

create index hosted_ci_census_requests_census on hosted_ci_census_requests (census_id) where census_id is not null;

-- The read role reads every new column: none holds a credential.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (attempt_started_at, conflict) on public.ci_workflow_runs to dispatch_reader;
  grant select (conflict) on public.ci_workflow_jobs to dispatch_reader;
  grant select (coverage_since, coverage_commit_at) on public.ci_event_positions to dispatch_reader;
  grant select (id, repo, workflow, branch, event, producer_request_id, created_at, deadline_at, receipt, receipt_sha256,
    published_at) on public.hosted_ci_censuses to dispatch_reader;
  grant select (id, repo, workflow, branch, event, grant_name, principal, caller_repository_id, caller_run_id,
    caller_run_attempt, registered_at, census_id) on public.hosted_ci_census_requests to dispatch_reader;
end
$$;
