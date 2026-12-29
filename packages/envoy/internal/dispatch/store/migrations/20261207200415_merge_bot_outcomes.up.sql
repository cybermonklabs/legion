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
