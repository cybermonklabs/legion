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
