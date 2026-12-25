-- 20261225064833_results_fill_runs.up.sql
--
-- The sixth of the seven migrations that store the facts the results reads rest on
-- (20261225064828 says which): the cursor of the one-time history fill. It adds:
--
--   results_fill_runs    one row: the phase the fill is in (phase, 1 to 3), the issue it is
--                        settling (issue_key), and when the run started and finished, so a rerun
--                        after a crash starts at the same issue.
--
-- The table is new and starts empty, so the statement takes no lock on an existing relation. No
-- earlier build reads or writes it: an image rollback leaves it in place, unread. The .down.sql
-- drops it.
create table results_fill_runs (
    singleton boolean primary key default true check (singleton),
    -- phase is 1, 2 or 3, which smallint holds.
    -- squawk-ignore prefer-bigint-over-smallint
    phase smallint not null check (phase between 1 and 3),
    issue_key text not null default '',
    started_at timestamptz not null,
    finished_at timestamptz
);
