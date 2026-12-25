-- Record launch bindings independently of the step projection and keep each report's body in its handoff.
create table workflow_run_launches (
    issue_key text not null references issues(key) on delete cascade,
    run_id uuid not null,
    launch bigint not null check (launch > 0),
    task text not null,
    kind text not null,
    place integer not null check (place >= 0),
    start_no bigint not null check (start_no > 0),
    session text not null check (session <> ''),
    binding_id uuid not null unique,
    execution_model text,
    ended_at timestamptz,
    retired boolean not null default false,
    primary key (issue_key, run_id, launch),
    unique (issue_key, task, kind, place, start_no, launch)
);

create table workflow_run_launch_seals (
    issue_key text not null references issues(key) on delete cascade,
    run_id uuid not null,
    launch bigint not null check (launch > 0),
    primary key (issue_key, run_id, launch)
);

create table workflow_run_reports (
    id uuid primary key default gen_random_uuid(),
    seq bigint generated always as identity,
    issue_key text not null,
    run_id uuid not null,
    launch bigint not null,
    after_receipt uuid references workflow_run_reports(id) on delete cascade,
    summary text not null,
    verdict text not null,
    commit_id text not null,
    return_to integer,
    failed_tasks text[] not null,
    rating integer,
    rating_reason text,
    handoff_id uuid references handoffs(id) on delete cascade,
    state text not null default 'accepted' check (state in ('accepted', 'returned', 'applied')),
    reason text not null default '',
    foreign key (issue_key, run_id, launch) references workflow_run_launches (issue_key, run_id, launch) on delete cascade,
    unique nulls not distinct (issue_key, run_id, launch, after_receipt),
    constraint workflow_run_reports_rating_pair check (
        (rating is null and rating_reason is null)
        or (rating is not null and rating_reason is not null
            and rating between 1 and 5 and char_length(rating_reason) between 1 and 2000)
    ),
    check ((state = 'returned') = (reason <> ''))
);

create unique index workflow_run_reports_standing on workflow_run_reports (issue_key, run_id) where state <> 'returned';
create index workflow_run_reports_latest on workflow_run_reports (issue_key, run_id, seq desc);
