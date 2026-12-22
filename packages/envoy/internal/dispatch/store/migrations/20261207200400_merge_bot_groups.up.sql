-- 20261207200400_merge_bot_groups.up.sql
--
-- The merge bot's groups (mergebot.Group): the group of ready pull requests the bot chose for a
-- repository at one pass of the merge window that judged it, one row each, written once.
--   repo          the repository, as DISPATCH_MERGE_WINDOW_REPOS names it.
--   id            the group's own id, a UUIDv7.
--   pass_at       database time: that of the window evaluation that judged the group, or, for a
--                 recheck of that judgement that changed the group, the time the recheck was
--                 recorded.
--   judgement     database-issued identity of the window evaluation, immutable on rechecks.
--   base_sha      the head of the default branch the group is built on.
--   members       the pull requests the group holds, in the order it applies them, as a JSON
--                 array: each one's number, the head the group holds it at and its delivery rank
--                 as the window read it, and, where set, the member it is stacked on (lower). A
--                 member an earlier release wrote can also hold its order link and its order
--                 holders, which no read uses now.
--   size          the configured maximum group size at that pass (N).
--   left_out      the pull requests of the window's admission list the group does not hold, as a
--                 JSON array (mergebot.LeftOut): each one's number; its head as judged; its
--                 delivery rank as the window read it, which tells a read whether its caller may
--                 see the pull request's issue; its reason, a fixed code (mergebot.LeftOutReason),
--                 never free text; the check that has not passed, for check_not_passed; the lower
--                 pull request it is behind, for waits_for_layer; the fact not read, for
--                 fact_not_read (a mergebot.LeftOutFact name); and, for stack_not_proven, the
--                 layer's own readiness, ready or the reason it would be left out for on its own,
--                 with the check, the lower pull request or the fact that reason names. Each of
--                 those is empty, or zero, where the row's reason names none.
--   mode          the bot's mode when it recorded the group: print, stage or land (off and drain
--                 record no group).
-- merge_bot_groups_judgement serves a repository's newest group (mergebot.Store.LastGroup), and
-- merge_bot_groups_pass_at its groups of one day (mergebotstore.Store.DayGroups).
--
-- merge_window_judgements is the sequence the merge window draws each judgement from while it
-- holds its lease, so the sequence's order is the judgements' order. merge_bot_judgements holds
-- each repository's newest accepted judgement: RecordGroup locks the row while it accepts a
-- judgement and decides whether the group changed, and an unchanged group still advances it.
-- merge_bot_outcome_claims holds when each repository's last outcome step was claimed
-- (mergebotstore.Store.ClaimOutcomeStep): a rate claim on the database's clock, not a held lease.
--
-- New tables, a sequence and their indexes: nothing existing is read, locked or rewritten, and the
-- release before this one neither reads nor writes them, so it rolls beside this one
-- (packages/envoy/internal/dispatch/store/README.md, "Rolling releases").
-- replaces: 20261207200400_merge_bot_groups.up.sql sha256:3ea509909908eec6ed6bf2ed6faf536f7395b0fb6eee34c9168de20422f5f4a7
-- replaces: 20261207200400_merge_bot_groups.up.sql sha256:9de2fecff730b361681351320d8049ce0f63c0972d02061fff1dd888067dc316
create table merge_bot_groups (
    repo text not null,
    id uuid not null,
    pass_at timestamptz not null,
    judgement bigint not null,
    base_sha text not null,
    members jsonb not null,
    -- mergebot.ParseGroupSizes bounds size to the positive math.MaxInt32 configuration domain.
    -- squawk-ignore prefer-bigint-over-int
    size integer not null,
    left_out jsonb not null,
    mode text not null,
    primary key (repo, id)
);

create index merge_bot_groups_pass_at on merge_bot_groups (repo, pass_at);

-- The window holds its lease while allocating an id, so sequence order is judgement order.
create sequence merge_window_judgements as bigint;

-- Lock one row per repository while accepting a judgement and deciding whether its
-- group changed. An unchanged group still advances this marker.
create table merge_bot_judgements (
    repo text primary key,
    judgement bigint not null
);

create index merge_bot_groups_judgement on merge_bot_groups (repo, judgement desc, pass_at desc, id desc);

-- This is a database-clock rate claim, not a held lease. The claimant releases
-- the ordinary pool connection before making any GitHub read.
create table merge_bot_outcome_claims (
    repo text primary key,
    claimed_at timestamptz not null
);
