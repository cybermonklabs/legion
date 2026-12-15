-- 20261215034029_ci_results_reads_owed.up.sql
--
-- The reads of CI-results runs that a failed read left owed. The GitHub intake reads the run that
-- each completed workflow_run event of a CI-results workflow names (delivery.Intake.readCIResultsRun);
-- where that read fails or is pending, or the envelope names no run it can read, the intake writes
-- a row here before it acknowledges the envelope, and the delivery reconcile's repair reads what
-- the row names and deletes it (delivery.Reconcile.repairCIResultsRuns). So no pass lists a
-- workflow's runs to find a run that no failure left owed.
--
-- ci_results_runs_owed: one row for each attempt of a run whose read is owed.
--   repository       the run's repository, owner/name, lowercased, as spec_check_run_reads keeps it.
--   run_id, attempt  the run and the attempt the envelope names. With the repository they are the
--                    key the read is recorded under, so the same failure owed twice is one row.
--   reads            how many reads of the repair left the run owed.
--   owed_at          when the read was first owed; owing it again leaves the row as it is.
--   next_read_at     when the repair reads the run next: owed_at, then later after each read that
--                    left it owed (delivery.ciResultsOwedBackoff).
--
-- ci_results_listings_owed: one row for each window of creation times over which an envelope that
-- named no run (a malformed run_id or run_attempt) owes a listing of its workflow's runs.
--   repository, workflow_path
--                    what the envelope names: the repository, lowercased, and the workflow's file.
--   created_since, created_until
--                    the window: the day before the run's completion as the envelope gives it
--                    (delivery.ciResultsOwedWindow). The same envelope gives the same window, so
--                    owing it again is one row.
--   listed_through   where the next listing of the window starts, null for created_since: the end
--                    of the longest prefix of the window's listing, oldest first, in which every
--                    run was done, written by a listing the repair's bound, a rate limit, the read
--                    cap or a run still open cut short, and never moved back
--                    (delivery.Reconcile.listOwed). A window too long for one pass is so listed
--                    over several, each going on where the last stopped.
--   reads, owed_at, next_read_at
--                    as above.
--
-- The repair drops a row once no report its read could find can still be fresh: a run owed more
-- than 72 days ago, or a window that ended more than 72 days ago (delivery.CIResultsReportReach).
--
-- Two new tables that no other table's key names: nothing existing is read, locked or rewritten,
-- and the release before this one neither reads nor writes them, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations"). Rolling back past it is an image rollback
-- alone: the release before lists the CI-results workflows' runs itself and reads none of these
-- rows.
create table ci_results_runs_owed (
    repository text not null check (repository = lower(repository)),
    run_id bigint not null check (run_id > 0),
    attempt bigint not null check (attempt > 0),
    reads bigint not null default 0,
    owed_at timestamptz not null,
    next_read_at timestamptz not null,
    primary key (repository, run_id, attempt)
);

create index ci_results_runs_owed_due on ci_results_runs_owed (next_read_at);

create table ci_results_listings_owed (
    repository text not null check (repository = lower(repository)),
    workflow_path text not null,
    created_since timestamptz not null,
    created_until timestamptz not null,
    reads bigint not null default 0,
    owed_at timestamptz not null,
    listed_through timestamptz,
    next_read_at timestamptz not null,
    primary key (repository, workflow_path, created_until),
    constraint ci_results_listings_owed_window check (created_since < created_until)
);

create index ci_results_listings_owed_due on ci_results_listings_owed (next_read_at);
