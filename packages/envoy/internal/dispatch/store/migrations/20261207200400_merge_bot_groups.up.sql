-- 20261207200400_merge_bot_groups.up.sql
--
-- The merge bot's groups (mergebot.Group): the group of ready pull requests the bot chose for a
-- repository at one pass of the merge window that judged it, one row each, written once.
--   repo          the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   id            the group's own id, a UUIDv7.
--   pass_at       the time of the pass that chose it.
--   base_sha      the head of the default branch the group is built on.
--   members       the pull requests the group holds, in the order it applies them, as a JSON
--                 array: each one's number, the head the group holds it at, and its delivery rank
--                 as the window read it.
--   size          the group size the rule gave at that pass (N).
--   failure_rate  the share of own failures the rule read (p).
--   sample        how many ended pull-request heads failure_rate was read over.
--   left_out      the pull requests of the window's admission list the group does not hold, as a
--                 JSON array (mergebot.LeftOut): each one's number; its delivery rank as the
--                 window read it, which tells a read whether its caller may see the pull
--                 request's issue; its reason, a fixed code (mergebot.LeftOutReason), never free
--                 text; the check that has not passed, for check_not_passed; the lower pull
--                 request it is behind, for waits_for_layer; and the fact not read, for
--                 fact_not_read (a mergebot.LeftOutFact name). Each of the last three is empty,
--                 or zero, for every other reason.
--   mode          the bot's mode when it recorded the group: print.
-- The index serves a repository's newest group (mergebot.Store.LastGroup) and its groups of one day
-- (DayGroups).
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). The census answers 0.
create table merge_bot_groups (
    repo text not null,
    id uuid not null,
    pass_at timestamptz not null,
    base_sha text not null,
    members jsonb not null,
    size integer not null,
    failure_rate double precision not null,
    sample integer not null,
    left_out jsonb not null,
    mode text not null,
    primary key (repo, id)
);

create index merge_bot_groups_pass_at on merge_bot_groups (repo, pass_at);
