-- 20261207200415_merge_bot_outcomes.up.sql
--
-- The merge bot's outcomes (mergebot.Outcome): how each pull-request head of a repository ended,
-- when it merged or left the merge queue, one row each, written once. A cancelled run ends no head
-- and writes no row.
--   repo       the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   number     the pull request.
--   head       the head that ended.
--   kind       landed (it merged), left_own_failure (it left the queue, and the cause of the
--              failed run that removed it names this pull request) or left_other (it left the
--              queue for any other reason).
--   ended_at   when the head ended.
--   group_sha  the head commit of GitHub's merge group it ended in, null for none.
--   group_id   the bot's group that held it (merge_bot_groups.id). Only tests set
--              mergebot.Outcome.GroupID, so every row the bot writes holds null, in every mode.
--   run        the GitHub Actions run of that merge group that decided the outcome, null for none.
--   test       the failed test whose cause names this pull request, null for none.
-- The index bounds a repository's ended heads by time (mergebot.Store.OutcomesBetween).
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (packages/envoy/internal/dispatch/store/README.md, "Rolling releases").
-- replaces: 20261207200415_merge_bot_outcomes.up.sql sha256:d60ced15125790e9595dcf525cbd9a58ad2c091dda5b2d5914f7e8cc00be0f47
-- replaces: 20261207200415_merge_bot_outcomes.up.sql sha256:cf4a8e8dac5f2b1027c3363245f56de9f47d222fd26d43591aada74326d3b6c9
create table merge_bot_outcomes (
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    kind text not null check (kind in ('landed', 'left_own_failure', 'left_other')),
    ended_at timestamptz not null,
    group_sha text,
    group_id uuid,
    run bigint,
    test text,
    primary key (repo, number, head)
);

create index merge_bot_outcomes_ended_at on merge_bot_outcomes (repo, ended_at desc);
