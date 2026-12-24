-- An issue's engine facts and its A2 work record. An issue or project with no engine state row
-- reads as mode a1 at epoch 1. An A2 report is a handoff that names its session request and
-- attempt, and the daemon publishes each A2 attempt's state on its role holder.
create table issue_engine_state (
    issue_key text primary key references issues(key) on delete cascade,
    run_epoch bigint not null default 1,
    mode text not null default 'a1',
    mode_epoch bigint not null default 1
);

create table project_engine_state (
    project_key text primary key references projects(key) on delete cascade,
    default_mode text not null default 'a1'
);

create table work_records (
    issue_key text primary key references issues(key) on delete cascade,
    record_revision bigint not null default 0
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
    payload jsonb not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    runtime_handle text unique
);

create index work_actions_issue on work_actions (issue_key);

create table work_delivery_sets (
    issue_key text primary key references work_records(issue_key) on delete cascade,
    record_revision bigint not null,
    verification_version bigint not null,
    delivers text not null,
    pull_requests jsonb not null,
    invalidated_at_revision bigint
);

create table work_obligations (
    obligation_id uuid primary key,
    issue_key text not null references issues(key) on delete cascade,
    kind text not null,
    source_kind text not null,
    source_id text not null,
    owed_since timestamptz not null,
    state text not null default 'open',
    record_revision bigint not null,
    unique (issue_key, kind, source_id)
);

create table repository_protected_bases (
    repo text not null,
    base_ref text not null,
    primary key (repo, base_ref)
);

create table issue_close_basis (
    issue_key text primary key references issues(key) on delete cascade,
    basis_revision bigint not null,
    work_record_revision bigint not null,
    verification_version bigint,
    holds boolean not null,
    unmet jsonb not null
);

alter table handoffs
    add column session_request_id uuid,
    add column attempt text,
    add column outcome text,
    add column evidence jsonb;

alter table issue_role_session_holders
    add column request_id uuid,
    add column attempt text,
    add column state text;
