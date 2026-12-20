-- 20261220005523_ci_suites.up.sql
--
-- Dispatch's CI record of check suites, their workflow runs and workflow jobs (INFRA-3663, plan
-- plan-ci-from-events v12.6, W2-E2). Only the CI-lane intake writes these tables
-- (internal/dispatch/cievents), from the GitHub deliveries the listener publishes on the CI lane and
-- the repair and backfill answers Dispatch publishes there. Each stream sequence is kept beside its
-- stream epoch (microseconds since the Unix epoch), as in ci_check_runs.
--
-- ci_check_runs.listed_attempt: the attempt n of the run's suite a filter=latest listing answer placed
--   the run in (plan D7, need 3); null for a run no listing answer named.
--
-- ci_workflow_jobs: the latest state of each workflow_job delivery, keyed by the job id, which is its
--   check-run id; never deleted (plan D7, need 6, and D5's count, which reads run_attempt). W2-E4
--   writes it.
--
-- ci_check_suites: one row per check suite, keyed by GitHub's check-suite id.
--   repository_id, repo, head_sha  as in ci_check_runs.
--   app_id, app_slug, status, conclusion, head_branch, latest_check_runs_count
--                        GitHub's fields of the suite (check_suite owns them, plan D4), as the newest
--                        state by updated_at, then status rank, holds them.
--   lists_pull_request   the suite's pull_requests member listed at least one pull request.
--   updated_at           GitHub's updated_at of the state held.
--   completed_attempt    the newest workflow-run attempt of the suite the record held when the intake
--                        stored a completed state of it, or applied that state again (plan D5: lane
--                        order decides at an equal second or a null start); null while the suite is
--                        not stored completed.
--   body_omitted, gone, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
--   read_at, read_status, read_phase, stream_seq, stream_epoch, delivery
--                        as in ci_check_runs.
--
-- ci_workflow_runs: one row per attempt of a workflow run, keyed by (run_id, run_attempt).
--   check_suite_id       the attempt's own workflow_run.check_suite_id: a suite's attempts are those
--                        whose check_suite_id is its id, never joined by run_id.
--   path                 the workflow file, cut to 1,000 bytes on a UTF-8 boundary.
--   event, head_branch, status, conclusion, updated_at
--                        GitHub's fields of the attempt, as the newest state by updated_at, then status
--                        rank, holds them.
--   on_default_branch    head_branch equals the repository's default branch.
--   run_started_at       the first start any message gave the attempt.
--   the facts            as in ci_check_runs.
--
-- New tables and a new nullable column: nothing existing is read, locked or rewritten (adding a
-- nullable column without a default changes only the catalog), and the release before this one
-- neither reads nor writes them, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). Rolling back past it is an image rollback alone: an earlier build ignores them.

-- listed_attempt holds a run attempt, which smallint holds.
-- squawk-ignore prefer-bigint-over-smallint
alter table ci_check_runs add column listed_attempt smallint;

create table ci_workflow_jobs (
    job_id bigint primary key,
    repo text not null,
    head_sha text not null,
    run_id bigint not null,
    -- run_attempt holds a run attempt, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    status text not null,
    conclusion text not null default '',
    started_at timestamptz,
    completed_at timestamptz,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create index ci_workflow_jobs_head on ci_workflow_jobs (lower(repo), head_sha);

create table ci_check_suites (
    check_suite_id bigint primary key,
    repository_id bigint not null,
    repo text not null,
    head_sha text not null,
    app_id bigint not null,
    app_slug text not null,
    status text not null,
    conclusion text not null default '',
    head_branch text not null default '',
    -- latest_check_runs_count holds GitHub's count of a suite's runs, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    latest_check_runs_count integer not null default 0,
    lists_pull_request boolean not null,
    updated_at timestamptz not null,
    -- completed_attempt holds a run attempt, which smallint holds.
    -- squawk-ignore prefer-bigint-over-smallint
    completed_attempt smallint,
    body_omitted boolean not null default false,
    gone boolean not null default false,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create index ci_check_suites_head on ci_check_suites (lower(repo), head_sha);

create table ci_workflow_runs (
    run_id bigint not null,
    -- run_attempt holds a run attempt, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    check_suite_id bigint not null,
    repo text not null,
    head_sha text not null,
    path text not null,
    event text not null,
    head_branch text not null default '',
    on_default_branch boolean not null default false,
    status text not null,
    conclusion text not null default '',
    run_started_at timestamptz,
    updated_at timestamptz not null,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null,
    primary key (run_id, run_attempt)
);

create index ci_workflow_runs_suite on ci_workflow_runs (check_suite_id);

-- A head's workflow runs, which the repair's view reads (W2-E4: need 9's quiet check, the head's last
-- delivery).
create index ci_workflow_runs_head on ci_workflow_runs (lower(repo), head_sha);

-- Need 9's heads (plan D7): a merge-group head, or a default-branch push head, stored in the last 30
-- days.
create index ci_workflow_runs_quiet_heads on ci_workflow_runs (first_stored_at)
    where event = 'merge_group' or on_default_branch;

-- Need 10's open attempts (plan D7).
create index ci_workflow_runs_open on ci_workflow_runs (check_suite_id) where status <> 'completed';
