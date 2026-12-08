-- 20261201131239_spec_check_run_reads.up.sql
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:cf455945ff8ff97f0ed93230ebbd5a13be5055f4690eeae9ce2db0cf621a0789
-- replaces: 20261201131239_spec_check_run_reads.up.sql sha256:6a688229a2443f8832565a5e8cb9e929c498f1ac26983d7d37bc9a163c348de6
--
-- One row per attempt of a CI-results run that Dispatch read with its own GitHub App, to record
-- the results of the checks of the spec files its job's report holds (spec_check_results) or to
-- refuse them. The row is the read's record, and a second read of the same run and attempt finds
-- it and records nothing:
--   repository     the run's repository, owner/name, lowercased, as every comparison of a
--                  repository is.
--   run_id, attempt
--                  the workflow run and the attempt read.
--   project_key    the project whose default repository the run is of.
--   workflow_path  the path of the run's own workflow file, as GitHub names the run's path.
--   event          the event the run ran on, as GitHub names it ('push', 'schedule').
--   head_sha       the 40-hex commit the run ran at.
--   outcome        'recorded': the read wrote the results of the run; 'refused': the run fails a
--                  condition of the read, and it wrote none.
--   reason_code, reason
--                  a refusal's code, upper case as the API's codes are, and its words; both null
--                  on a recorded read.
--   results        how many results the read wrote: 0 on a refused read.
--   read_at        when the row was written.
-- One writer inserts a row (specresults.RecordRead, specresults.RefuseRead), first in the
-- transaction that writes the read's results, with `on conflict do nothing`: of two readers of one
-- run and attempt at once, the second waits on the first's row and writes nothing once the first
-- commits. The boot's repository-rename pass (store.RewriteRenamedRepositories, its line
-- spec_check_run_reads.repository) moves a row to its repository's new name, and deletes one whose
-- key the new name already holds, so a run listed under the new name finds its read; nothing else
-- updates or deletes a row. The table has no foreign key, so no write here locks another table
-- and no delete elsewhere removes a row.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (`internal/dispatch/store/README.md`). The census answers 0, and
-- rolling back past it is an image rollback alone; by hand,
-- 20261201131239_spec_check_run_reads.down.sql drops an empty table and refuses one that holds a
-- read, whose results stay.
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
-- so the next boot of a release carrying this migration applies it again.
--
-- Migration `20261201131239_spec_check_run_reads` creates `spec_check_run_reads`, one row for each
-- attempt of a CI-results run Dispatch read with its own GitHub App to record the results of the
-- checks of the spec files its jobs' reports hold.
-- A row names the run's repository (`owner/name` in lower case), the run and its attempt, which
-- are its primary key, the project whose default repository the run is of, the path of the run's
-- workflow file and its event as GitHub names them, the commit the run ran at, the outcome
-- (`recorded`, the read wrote the run's results, or `refused`, the run failed a condition of the
-- read and it wrote none), a refusal's code and words (null on a recorded read, and a table check
-- holds the pair to the outcome), how many results the read wrote (0 on a refusal) and `read_at`.
-- The one writer (`specresults.RecordRead` and `specresults.RefuseRead`) inserts the row first in
-- the transaction that writes the read's results, with `on conflict (repository, run_id, attempt)
-- do nothing`: a second read of the same run and attempt finds the row and writes nothing, and of
-- two readers at once the second's insert waits on the first's uncommitted row and writes nothing
-- once the first commits.
-- A result such a read writes names the read as its recorder (`specresults.ReadSession`, the
-- principal of the run's workflow, and the run and attempt read, `model.SpecCheckRecorder.Read`),
-- a member a release before it does not know and a reader of the session and the principal alone
-- reads past.
-- Only the boot's repository-rename pass writes a row after its insert: it moves a row to its
-- repository's new name, and deletes one whose key the new name already holds (below), so a run
-- listed under the new name finds its read; the table has no foreign key.
-- A new table: nothing existing is read, locked or rewritten, the previous release neither reads
-- nor writes it, and its census answers `0`.
-- Rolling back past it is an image rollback alone.
-- By hand, `20261201131239_spec_check_run_reads.down.sql` refuses while the table holds a row,
-- saying why, and changes nothing: the results those reads wrote stay in `spec_check_results`, and
-- without the reads' record a release that carries the migration would read each run GitHub still
-- holds the report of again and write its results a second time.
-- On an empty table it drops the table and deletes the version row, in one transaction, so the
-- next boot of a release that carries the migration applies it again.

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
