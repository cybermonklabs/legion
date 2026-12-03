-- 20261201131239_spec_check_run_reads.up.sql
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
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). The census answers 0, and rolling back past it is an image rollback alone; by
-- hand, 20261201131239_spec_check_run_reads.down.sql drops an empty table and refuses one that
-- holds a read, whose results stay.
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
