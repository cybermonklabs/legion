-- Keep engine replies and their work records across retries and process restarts.
create table engine_requests (
    request_id uuid primary key,
    issue_key text references issues(key) on delete cascade,
    repository text,
    kind text not null,
    requester jsonb not null,
    payload_digest bytea not null,
    answer text not null,
    reason text,
    current_revision bigint not null,
    result jsonb not null,
    answered_at timestamptz not null default now(),
    constraint engine_request_scope check (
        (kind = 'protected_bases' and issue_key is null and repository is not null)
        or (kind <> 'protected_bases' and issue_key is not null and repository is null)
    )
);
create index engine_requests_issue on engine_requests (issue_key);

create table work_records (
    issue_key text primary key references issues(key) on delete cascade,
    record_revision bigint not null default 0
);

create table work_tasks (
    issue_key text not null references issues(key) on delete cascade,
    task_id text not null,
    state text not null default 'open',
    disposition jsonb,
    last_movement_at timestamptz,
    primary key (issue_key, task_id)
);

create table work_decisions (
    decision_id uuid primary key,
    issue_key text not null references work_records(issue_key) on delete cascade,
    record_revision bigint not null,
    payload jsonb not null,
    unique (issue_key, record_revision)
);

create table work_actions (
    action_id uuid primary key,
    decision_id uuid not null references work_decisions(decision_id) on delete cascade,
    issue_key text not null references work_records(issue_key) on delete cascade,
    kind text not null,
    request_id uuid unique
);
create index work_actions_decision on work_actions (decision_id);
create index work_actions_issue on work_actions (issue_key);

create table work_session_requests (
    request_id uuid primary key,
    issue_key text not null references issues(key) on delete cascade,
    task_id text not null,
    action_id uuid unique references work_actions(action_id) on delete cascade,
    role text not null,
    model text,
    work_label text,
    state text not null default 'wanted',
    current_attempt uuid,
    session_id text,
    agent_key text,
    run_epoch bigint not null default 1,
    mode_epoch bigint not null default 1,
    runtime_handle text unique,
    brief text,
    checkout jsonb,
    inputs jsonb not null default '[]'::jsonb
);
create index work_session_requests_issue_task on work_session_requests (issue_key, task_id);

create table work_pr_bindings (
    repo text not null,
    number bigint not null,
    issue_key text not null references issues(key) on delete cascade,
    task_id text not null,
    carrier_issue text not null,
    claims_receipt boolean not null default true,
    primary key (repo, number, issue_key)
);
create index work_pr_bindings_issue on work_pr_bindings (issue_key, task_id);
create unique index work_pr_bindings_receipt on work_pr_bindings (repo, number) where claims_receipt;

create table work_delivery_sets (
    issue_key text primary key references work_records(issue_key) on delete cascade,
    record_revision bigint not null,
    verification_version bigint not null,
    delivers text not null,
    pull_requests jsonb not null
);
