-- replaces: 20261206044103_merge_group_cancel.up.sql sha256:556e85bd44fdeae2d1fb9e2c4b94403e63d27cdcf369eb3b40b72e8b74bcd320
-- replaces: 20261206044103_merge_group_cancel.up.sql sha256:6f65a17ce4da0c1fe43fe39009b5d08ce0f0f84c2462d55b56725ef88f0d1534
-- replaces: 20261206044103_merge_group_cancel.up.sql sha256:c7ffddaf6f78ab74d520909979dc002423497bdc9a9b2a824830d1797a1834af
create table merge_group_cancel_events (
    id bigint generated always as identity primary key,
    delivery_key text not null,
    source_guid text not null,
    repo text not null,
    workflow text not null,
    action text not null check (action in ('checks_requested', 'destroyed')),
    head_ref text not null,
    head_sha text not null,
    base_ref text not null,
    base_sha text not null,
    reason text,
    issued_at timestamptz not null,
    received_at timestamptz not null,
    next_due_at timestamptz not null,
    first_snapshot_at timestamptz,
    first_branch_sha text,
    first_base_sha text,
    second_snapshot_at timestamptz,
    second_branch_sha text,
    second_base_sha text,
    owner_token text,
    claim_expires_at timestamptz,
    request_deadline timestamptz,
    waiting_worker text,
    decided_at timestamptz,
    outcome text,
    unique (delivery_key, workflow),
    check ((first_snapshot_at is null) = (first_branch_sha is null)
        and (first_snapshot_at is null) = (first_base_sha is null)),
    check ((second_snapshot_at is null) = (second_branch_sha is null)
        and (second_snapshot_at is null) = (second_base_sha is null)),
    check ((owner_token is null) = (claim_expires_at is null)
        and (owner_token is null) = (request_deadline is null)),
    check (waiting_worker is null or owner_token is not null),
    check ((decided_at is null) = (outcome is null)),
    check (decided_at is null or owner_token is null)
);

-- The open events in the order they fall due: the worker's claim and its read of the next due time.
create index merge_group_cancel_events_due on merge_group_cancel_events (next_due_at) where decided_at is null;

create table merge_group_cancel_calls (
    repo text not null,
    run_id bigint not null,
    delivery_guid text not null,
    state text not null check (state in ('attempting', 'answered', 'unknown')),
    attempt_owner text not null,
    attempted_at timestamptz not null,
    http_status integer,
    answered_at timestamptz,
    primary key (repo, run_id),
    check ((state = 'answered') = (http_status is not null)),
    check (state <> 'answered' or answered_at is not null),
    check (state <> 'attempting' or answered_at is null)
);
