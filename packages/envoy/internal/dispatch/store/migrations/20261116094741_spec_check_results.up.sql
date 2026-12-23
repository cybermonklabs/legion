-- 20261116094741_spec_check_results.up.sql
-- replaces: 20261116094741_spec_check_results.up.sql sha256:5356fef3c095ed30edaa36d6c15bcf3b595861725c7a48eafc274ccaca75739c
-- replaces: 20261116094741_spec_check_results.up.sql sha256:bc79a2499618c4e68c5565f2c2ce845c4bbaf8a6fb40cc0311f8c4f4d7bb5018
--
-- One row per result a CI job wrote for a check of the spec files of its commit
-- (POST /api/v1/projects/{key}/results, with a results token the secrets broker minted for the
-- job's run). The row holds who and what Dispatch read, never what the caller said of itself:
--   seq               Dispatch's record order, which the read orders by.
--   project_key       the project whose results the token writes, or whose default repository
--                     the run Dispatch read is of.
--   repository        the run's repository, owner/name, as the token or Dispatch's read of the
--                     run names it.
--   check_id          the check's id as the files hold it.
--   commit_sha        the commit of the run, from its token or Dispatch's read of it, which the
--                     result is for: 40 hex digits as this migration checks it; 20261221052956
--                     also admits a SHA-256 repository's 64 (commitid.Valid).
--   procedure_digest  the check's digest as the files at that commit hold it.
--   job, leg          the job of the run's check run and its matrix values ('' for a job with no
--                     matrix), read from the check run's name against the workflow file the job
--                     ran (specresults.JobOfCheckRun, legOf).
--   check_run_id, run_id, attempt
--                     the run's check run, workflow run and attempt, from the token or from
--                     Dispatch's read of the run.
--   verdict           'pass', 'fail' or 'could_not_run'.
--   attestation       the in-toto statement the read answers, whole.
--   session           the recorder's session: a results token's, its workflow's own, or
--                     `dispatch:ci-results-read` for a result Dispatch wrote from its own read
--                     of the run (specresults.ReadSession).
--   recorded_at       when the row was written.
-- Nothing updates or deletes a row: a result is a record of one run, and another run, another
-- attempt or another leg is another row. One writer inserts them (specresults.Insert). The
-- table has no foreign key, so no delete elsewhere removes a row and no write here locks another
-- table; the route has already found the project the token names.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). Rolling back past it is an image rollback alone.
-- replaces: 20261116094741_spec_check_results.up.sql sha256:1a1b3fce6c0d6ae0fdb733d15fe64fb1da7b612763c6752e466ab63a452538f8
-- replaces: 20261116094741_spec_check_results.up.sql sha256:6bb2fcff539d7fd6b5e074acb2f627a8474b1a56871db8841df4b60670f044d4
-- replaces: 20261116094741_spec_check_results.up.sql sha256:fa427f49df9006db033d29cfc666e0f0e8dede3d230d8655338bfdc834b13848
--
-- From a later release's `20261201131239_spec_check_run_reads` on, Dispatch also writes results
-- from its own read of a CI run, each with session `dispatch:ci-results-read` rather than a
-- token's workflow session.
--
-- `spec_check_results_commit` on `(project_key, commit_sha, check_id)` serves the read of one
-- project's results at one commit.

create table spec_check_results (
    id uuid primary key default gen_random_uuid(),
    seq bigint generated always as identity unique,
    project_key text not null,
    repository text not null,
    check_id text not null,
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    procedure_digest text not null,
    job text not null,
    leg text not null,
    check_run_id bigint not null check (check_run_id > 0),
    run_id bigint not null check (run_id > 0),
    attempt integer not null check (attempt > 0),
    verdict text not null check (verdict in ('pass', 'fail', 'could_not_run')),
    attestation jsonb not null,
    session text not null,
    recorded_at timestamptz not null default now()
);

-- The read: every result of one project at one commit, by check, in record order.
create index spec_check_results_commit on spec_check_results (project_key, commit_sha, check_id);
