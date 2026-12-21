-- 20261208135834_merge_window_stack_lending.up.sql
-- replaces: 20261208135834_merge_window_stack_lending.up.sql sha256:8e150860ddf75fc34b79580a64c3b4723a92c82f02c9029154c96319952997b6
--
-- The merge window's stack lending from each repository's last completed pass: one row per
-- eligible ready upper layer that lends to an open lower pull request (mergewindow's
-- stackLending). The answer selects a lender using the caller's readable rank inputs.
-- Completion replaces the repository's rows in the transaction that records its completed
-- input, so an incomplete pass leaves the last completed pass's lending intact.
--   repo          the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   lower_pr      the lower layer, the pull request that counts at the lent rank.
--   lower_issue   the Dispatch issue of the lower layer, whose rank the window read.
--   lender_pr     the ready upper layer that lends its rank.
--   lender_issue  the Dispatch issue of the lender, another issue than lower_issue.
--   stack_number  the GitHub stack of the lender as the pass read it, and stack_trunk that
--   stack_trunk   stack's trunk branch.
--   pass_at       when the pass that computed the row completed.
-- A pull request with no issue, or whose issue's rank the pass could not read, has no row, as
-- either layer: a rank read names issues alone.
--
-- No foreign key: a row names issues by key and stays until the next completed pass, so a
-- foreign key to issues or projects would add a lock on those tables to every pass's
-- write and to every delete of an issue, for rows the read joins to issues anyway (it answers a
-- row only where the caller reads both issues). No trigger: nothing waits on a write here.
-- The index on lower_issue serves the read, which asks for the rows of the requested issues.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"). Rolling back past it is an image rollback alone.
create table merge_window_stack_lending (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    lower_pr integer not null,
    lower_issue text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    lender_pr integer not null,
    lender_issue text not null,
    -- Stack numbers already use integer in pull_request_window_facts.stack_number.
    -- squawk-ignore prefer-bigint-over-int
    stack_number integer not null,
    stack_trunk text not null,
    pass_at timestamptz not null,
    primary key (repo, lower_pr, lender_pr),
    check (lower_pr > 0 and lender_pr > 0 and lower_pr <> lender_pr),
    check (lower_issue <> '' and lender_issue <> '' and lower_issue <> lender_issue),
    check (stack_number > 0 and stack_trunk <> '')
);
create index merge_window_stack_lending_lower_issue on merge_window_stack_lending (lower_issue);
