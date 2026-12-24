-- Record each member's departure with its head, reason, run and failed test.
-- The partial index keeps unchanged heads with own failures or conflicts out of
-- later groups and supplies the issue-reporting work.
-- Rollout: add a bot-only table and index, leaving released print records intact.
-- Apply before stage/land activation; production remains off/print until approval.
create table merge_bot_staging_left (
    repo text not null,
    staging uuid not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number int not null,
    head text not null,
    issue_key text not null,
    reason text not null,
    run bigint not null,
    test text not null,
    primary key (repo, staging, number)
);

create index merge_bot_staging_left_excluded on merge_bot_staging_left (repo, number, head)
    where reason in ('own_failure', 'conflict');
