-- The merge bot lands a tested group with no merge queue: it squash-merges each member, or a
-- stack's top layer, itself. Its journal keeps each merge before the bot posts merge-bot success
-- on the member's head, so another process can set merge-bot back to failure on a head that did
-- not merge, and settle a merge whose answer was lost without merging twice. main_sha is the
-- commit main stood at when the bot read it before the post: a merge found done counts as the
-- bot's own only on that parent. A row is open until its merge is confirmed (commit_sha) or
-- merge-bot is failure on its head again (revoked_at); a refused merge keeps GitHub's reason in
-- failure. stack_request is the asynchronous merge request a stack's layer rides in, stack_top its
-- top layer.
--
-- Rollout: merge_bot_queue_actions and merge_bot_foreign_dequeues are the merge-queue landing's,
-- which reaches a release only together with this migration, so no released build reads either:
-- the queue journal becomes the merge journal in place, and the foreign-entry journal goes.
-- squawk-ignore renaming-table
alter table merge_bot_queue_actions rename to merge_bot_merges;
-- squawk-ignore ban-drop-column
alter table merge_bot_merges drop column action, drop column reason, drop column response;
alter table merge_bot_merges
    add column commit_sha text not null default '',
    add column main_sha text not null default '',
    add column stack_request text not null default '',
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    add column stack_top integer not null default 0,
    add column revoked_at timestamptz;
-- The table holds no row in any released database (see Rollout), so a plain build locks nothing
-- that a running build waits on.
-- squawk-ignore require-concurrent-index-creation
create unique index merge_bot_merges_open on merge_bot_merges (repo, staging, number, head)
    where confirmed_at is null and revoked_at is null;
-- squawk-ignore require-concurrent-index-creation
create unique index merge_bot_merges_confirmed on merge_bot_merges (repo, staging, number, head)
    where confirmed_at is not null;
-- squawk-ignore ban-drop-table
drop table merge_bot_foreign_dequeues;
