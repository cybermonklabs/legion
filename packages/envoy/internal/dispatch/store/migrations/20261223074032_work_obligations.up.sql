-- Keep attempt receipts and the work they owe when no architect is running.
create table work_obligations (
    obligation_id uuid primary key,
    addressed_issue text not null references issues(key) on delete cascade,
    kind text not null,
    source_kind text not null,
    source_id text not null,
    subject_issue text references issues(key) on delete set null,
    owed_since timestamptz not null,
    deadline timestamptz not null,
    state text not null,
    cancel_reason text,
    record_revision bigint not null,
    unique (addressed_issue, kind, source_id)
);

create table issue_session_facts (
    issue_key text not null references issues(key) on delete cascade,
    fact_id uuid not null,
    recorded_at timestamptz not null,
    run_epoch bigint not null,
    agent_key text,
    proves_running boolean not null,
    payload jsonb not null,
    primary key (issue_key, fact_id)
);

create index issue_session_facts_by_attempt on issue_session_facts
    (issue_key, run_epoch, (payload->>'request_id'), (payload->>'session_attempt'), recorded_at desc);

create table work_reports (
    issue_key text not null references issues(key) on delete cascade,
    report_id uuid not null,
    task_id text not null,
    session_request_id uuid not null,
    session_attempt uuid not null,
    state text not null,
    payload jsonb not null,
    primary key (issue_key, report_id),
    unique (issue_key, session_request_id, session_attempt)
);

create index work_reports_credited_by_task on work_reports (issue_key, task_id)
    where state = 'credited';
