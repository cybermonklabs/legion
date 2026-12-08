-- 20261116094741_spec_check_results.up.sql
-- replaces: 20261116094741_spec_check_results.up.sql sha256:5356fef3c095ed30edaa36d6c15bcf3b595861725c7a48eafc274ccaca75739c
-- replaces: 20261116094741_spec_check_results.up.sql sha256:bc79a2499618c4e68c5565f2c2ce845c4bbaf8a6fb40cc0311f8c4f4d7bb5018
--
-- One row per result a CI job wrote for a check of the spec files of its commit
-- (POST /api/v1/projects/{key}/results, with a results token the secrets broker minted for the
-- job's run). The row holds who and what Dispatch read, never what the caller said of itself:
--   seq               Dispatch's record order, which the read orders by.
--   project_key       the project whose results the token writes.
--   repository        the run's repository, owner/name, as the token names it.
--   check_id          the check's id as the files hold it.
--   commit_sha        the 40-hex commit of the run's token, which the result is for.
--   procedure_digest  the check's digest as the files at that commit hold it.
--   job, leg          the name of the run's check run, cut at its last " (": the job, and its
--                     matrix values ('' with no matrix).
--   check_run_id, run_id, attempt
--                     the run's check run, workflow run and attempt, from the token.
--   verdict           'pass', 'fail' or 'could_not_run'.
--   attestation       the in-toto statement the read answers, whole.
--   session           the session of the token, its workflow's own.
--   recorded_at       when the row was written.
-- Nothing updates or deletes a row: a result is a record of one run, and another run, another
-- attempt or another leg is another row. One writer inserts them (insertSpecCheckResult). The
-- table has no foreign key, so no delete elsewhere removes a row and no write here locks another
-- table; the route has already found the project the token names.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). The census answers 0, and
-- rolling back past it is an image rollback alone.
--
-- Dispatch can also write results from its own CI run read since
-- `20261201131239_spec_check_run_reads`. Such a result has session `dispatch:ci-results-read`
-- rather than the token's workflow session.
--
-- `spec_check_results_commit` on `(project_key, commit_sha, check_id)` serves the read of one
-- project's results at one commit.
--
-- Migration `20261116094741_spec_check_results` creates `spec_check_results`, one row per result
-- of a check of the spec files at the commit a CI run tested, which a CI job wrote with its
-- results token (`POST /api/v1/projects/{key}/results`) or Dispatch's own read of a CI-results run
-- wrote (`20261201131239_spec_check_run_reads.up.sql`).
-- A row names the project, the repository, the check, the commit, the check's procedure digest,
-- the job and the leg read from the run's check run, the check run, the workflow run and its
-- attempt, the verdict (`pass`, `fail` or `could_not_run`), the in-toto statement the read
-- answers, the session of the token (`dispatch:ci-results-read` on a result Dispatch's own read of
-- the run wrote, `20261201131239_spec_check_run_reads.up.sql`) and `recorded_at`, and `seq`, Dispatch's record order,
-- which the read orders by.
-- Nothing updates or deletes a row: another run, attempt or leg is another row, and the table has
-- no foreign key, so no delete of another table removes one.
-- `spec_check_results_commit` on `(project_key, commit_sha, check_id)` serves the read of one
-- project's results at one commit.
-- A new table: nothing existing is read, locked or rewritten, the previous release neither reads
-- nor writes it, and its census answers `0`.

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
