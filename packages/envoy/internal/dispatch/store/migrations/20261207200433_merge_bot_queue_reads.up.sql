-- 20261207200433_merge_bot_queue_reads.up.sql
--
-- The merge bot's queue reads (mergebot.QueueRead): each read of a repository's merge queue that
-- the merge window's reconcile made, one row each, with the entries it found by merge group, which
-- the window's merge_window_queues (one row per repository, overwritten at each read) and
-- merge_window_merge_groups (no members) do not keep.
--   repo     the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   read_at  when that read began.
--   groups   the read's entries by the merge group GitHub builds for them, as a JSON array: each
--            group's head commit (none for the entries GitHub builds no merge group for) and its
--            entries, front first, each with the pull request it names, that pull request's head
--            as it names it, and its place as GitHub numbers it.
-- The primary key serves a repository's reads of one day (mergebotstore.Store.DayQueueReads).
-- The GIN index serves head-containment queries, including a head's previous entry lookup.
--
-- No trigger: the queue read writes every read here, and nothing wakes on it.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one
-- (packages/envoy/internal/dispatch/store/README.md, "Rolling releases").
-- replaces: 20261207200433_merge_bot_queue_reads.up.sql sha256:d79619a44fbbf8865397f6ff2be2504e76cc1036ca8342411dbbc6b50936084e
-- replaces: 20261207200433_merge_bot_queue_reads.up.sql sha256:b6c4bf0e27255a24f592ca251835aa66b1b8222db38ce1e2862f35211b6927fa
create table merge_bot_queue_reads (
    repo text not null,
    read_at timestamptz not null,
    groups jsonb not null,
    primary key (repo, read_at)
);
create index merge_bot_queue_reads_groups on merge_bot_queue_reads using gin (groups jsonb_path_ops);
-- Only rare incomplete reads belong here; entry-ambiguity lookups do not scan complete history.
create index merge_bot_queue_reads_unnamed on merge_bot_queue_reads (repo, read_at)
    where jsonb_path_exists(groups, '$[*].entries[*] ? (!exists(@.number) || @.number == null || @.number == 0 || !exists(@.head) || @.head == null || @.head == "")');
