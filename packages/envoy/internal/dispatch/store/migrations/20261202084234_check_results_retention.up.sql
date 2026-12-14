-- 20261202084234_check_results_retention.up.sql
--
-- The state of the check-result retention (api/results_retention.go), the pass of the maintenance
-- loop that deletes the superseded results of done issues a week after both their issues closed,
-- keeping every result at an open or merged pull request's head, each check's newest result for
-- each role, and every result of a check whose `when` was not before_merge.
--
-- check_results_retention is one row: the pass's cursor over the done issues in (closed_at, key)
-- order, and the run in progress. A run walks that order from its start, judging each done issue
-- once, and judges again the issues check_results_retention_held names.
--   cursor_closed_at, cursor_issue_key  the last issue the run judged whole; null at the start of
--                                       the order.
--   run_started_at      the first pass of the run in progress; null before the first pass.
--   run_ended_at        the pass the run ended at, null while it runs: the cursor had no done
--                       issue left that closed a week before, and every pair held for GitHub had
--                       been read in the run. The first pass 24 hours after run_started_at, once
--                       the run ended, starts the next run from the start of the order.
--   first_run_ended_at  the pass the first run ended at; it logs that once, and no later run sets
--                       it again.
--   issues_judged, results_deleted, pairs_held, pairs_read, pairs_incomplete
--                       the run's totals, which the first run's end logs.
--
-- check_results_retention_held is one row for each (repository, commit) pair of an issue that the
-- pass must judge again: a candidate result there was kept for a reason that can change.
--   issue_key   the check's issue the result is of.
--   repository  the repository GitHub is read in for the commit, in lower case;
--               '' for a result whose repository resolves to none.
--   commit_sha  the result's commit.
--   held_at     the pass that last judged the pair and kept it; the pass judges first the held
--               issues with a github_unanswered pair never read, then the others oldest first,
--               so each is judged in turn.
--   reason      open_pull_request: the commit is the head of an open pull request, which may
--               still close unmerged; github_unanswered: no read of GitHub has answered whole
--               for the pair yet.
--   read_at     the pass's last read of GitHub for the pair, null while none was made: a run
--               ends only once each pair held for GitHub was read in it.
-- A held row goes with its issue (on delete cascade): a deleted issue's results go with it, and
-- nothing is left to judge.
--
-- Two new tables, which the release before this one neither reads nor writes, so the two roll side
-- by side (cmd/dispatch/README.md, "Database migrations"). The foreign key takes SHARE ROW EXCLUSIVE
-- on issues while it installs its triggers; no existing table is rewritten. Rolling back past
-- this migration is an image rollback alone.
create table check_results_retention (
    id boolean primary key default true check (id),
    cursor_closed_at timestamptz,
    cursor_issue_key text,
    run_started_at timestamptz,
    run_ended_at timestamptz,
    first_run_ended_at timestamptz,
    issues_judged bigint not null default 0,
    results_deleted bigint not null default 0,
    pairs_held bigint not null default 0,
    pairs_read bigint not null default 0,
    pairs_incomplete bigint not null default 0,
    check ((cursor_closed_at is null) = (cursor_issue_key is null))
);

insert into check_results_retention default values;

create table check_results_retention_held (
    issue_key text not null references issues (key) on delete cascade,
    repository text not null,
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    held_at timestamptz not null,
    reason text not null check (reason in ('open_pull_request', 'github_unanswered')),
    read_at timestamptz,
    primary key (issue_key, repository, commit_sha)
);
