-- The merge bot's journal of each queue entry it removes because no enqueue of its own journal
-- wrote it: the intent before the removal is sent, so another process can settle an answer lost to
-- a crash, GitHub's answer after it, and when the pull request's issue was told. An entry names no
-- staging, so it keeps a table of its own beside merge_bot_queue_actions, whose rows all do.
-- Rollout: a new table that no released build reads or writes; production keeps the bot off or in
-- print mode until the owner's cutover, and only land and drain write it.
create table merge_bot_foreign_dequeues (
    id bigint generated always as identity primary key,
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    issue_key text not null default '',
    intended_at timestamptz not null default clock_timestamp(),
    confirmed_at timestamptz,
    response jsonb,
    failure text not null default '',
    told_at timestamptz,
    comment_id text
);

-- One unsettled intent for each entry: a later pass resends or settles it rather than journalling
-- a second.
create unique index merge_bot_foreign_dequeues_unsettled on merge_bot_foreign_dequeues (repo, number, head)
    where confirmed_at is null and failure = '';

-- The teller's work: removals confirmed and not yet told.
create index merge_bot_foreign_dequeues_untold on merge_bot_foreign_dequeues (repo, id)
    where confirmed_at is not null and told_at is null;
