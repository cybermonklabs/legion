-- 20261201131239_spec_check_run_reads.up.sql
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:cf455945ff8ff97f0ed93230ebbd5a13be5055f4690eeae9ce2db0cf621a0789
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:6a688229a2443f8832565a5e8cb9e929c498f1ac26983d7d37bc9a163c348de6
--
-- One row per attempt of a CI-results run that Dispatch read with its own GitHub App, to record
-- the results of the checks of the spec files its job's report holds (spec_check_results) or to
-- refuse them. The row is the read's record, and a second read of the same run and attempt finds
-- it and records nothing:
--   repository     the run's repository, owner/name, lowercased, as specresults writes it and
--                  looks a run up (specresults.ReadOf).
--   run_id, attempt
--                  the workflow run and the attempt read.
--   project_key    the project whose default repository the run is of.
--   workflow_path  the path of the run's own workflow file, as GitHub names the run's path.
--   event          the event the run ran on, as GitHub names it ('push', 'schedule').
--   head_sha       the commit the run ran at: 40 hex digits as this migration checks it;
--                  20261221052958 also admits a SHA-256 repository's 64 (commitid.Valid).
--   outcome        'recorded': the read wrote the results of the run; 'refused': the run fails a
--                  condition of the read, and it wrote none.
--   reason_code, reason
--                  a refusal's code, upper case as the API's codes are, and its words; both null
--                  on a recorded read.
--                  The table's check holds both to the outcome.
--   results        how many results the read wrote: 0 on a refused read.
--   read_at        when the row was written.
-- One writer inserts a row (specresults.RecordRead, specresults.RefuseRead), first in the
-- transaction that writes the read's results, with `on conflict do nothing`: of two readers of one
-- run and attempt at once, the second waits on the first's row and writes nothing once the first
-- commits. Until a later release removed it, the boot's repository-rename pass also wrote a row
-- after its insert, moving it to its repository's new name. After that removal, no statement
-- updated or deleted a row. The table has no foreign key, so no write here locks another table and
-- no delete elsewhere removes a row.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`), and
-- rolling back past it is an image rollback alone; by hand,
-- 20261201131239_spec_check_run_reads.down.sql drops an empty table and refuses one that holds a
-- read, whose results stay.
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:1f4233749bef7e5315c12cf5758b37468c50032318fbb8d53a4fe7cdb63d01d1
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:5ac17bc73364f3e04f0adde8469f3d4328d152f352575a9fb961713cb942de27
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:c9dfddfbc11f215e6c91de9f1d0d28a332fb33fc752630fcef9bc5eb68938457
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:f84abad788eee3fb06f2b9cb45c7f09791ae0158996aa4df116a5c2504f737ee
--
-- `specresults.RefuseRead` writes only a refusal receipt, using the same conflict key. The result
-- names the read as its recorder: `specresults.ReadSession`, the workflow principal, and the run
-- and attempt (`model.SpecCheckRecorder.Read`). The preceding release did not know the `Read`
-- member but a reader of session and principal still reads both.
--
-- On a nonempty table the down migration states why it refuses and changes nothing. The results
-- stay in `spec_check_results`; without the receipts, a release carrying this migration could read
-- each run again while GitHub still holds its report and write its results a second time. If the
-- table is empty, the down migration drops it and deletes the version row in the same transaction,
-- so a release carrying this migration applies it again at its next boot with
-- DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on.

create table spec_check_run_reads (
    repository text not null check (repository = lower(repository)),
    run_id bigint not null check (run_id > 0),
    attempt integer not null check (attempt > 0),
    project_key text not null,
    workflow_path text not null,
    event text not null,
    head_sha text not null check (head_sha ~ '^[0-9a-f]{40}$'),
    outcome text not null check (outcome in ('recorded', 'refused')),
    reason_code text,
    reason text,
    results integer not null check (results >= 0),
    read_at timestamptz not null default now(),
    primary key (repository, run_id, attempt),
    -- Each null test is spelled out: a check whose expression is null passes.
    constraint spec_check_run_reads_reason check (
        (outcome = 'recorded' and reason_code is null and reason is null)
        or (outcome = 'refused' and reason_code is not null and reason_code ~ '^[A-Z][A-Z0-9_]*$'
            and reason is not null and reason <> '' and results = 0)
    )
);
