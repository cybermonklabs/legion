-- replaces: 20261223055133_ci_suites.up.sql sha256:a0e0d5c575a3de2b441b5c4d66d5385649eb804b2e66ea1b205957fecbd438d1
-- listed_attempt holds a run attempt, which smallint holds.
-- squawk-ignore prefer-bigint-over-smallint
alter table ci_check_runs add column listed_attempt smallint;

create table ci_workflow_jobs (
    job_id bigint primary key,
    repo text not null,
    head_sha text not null,
    run_id bigint not null,
    -- run_attempt holds a run attempt, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    status text not null,
    conclusion text not null default '',
    started_at timestamptz,
    completed_at timestamptz,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create index ci_workflow_jobs_head on ci_workflow_jobs (lower(repo), head_sha);

create table ci_check_suites (
    check_suite_id bigint primary key,
    repository_id bigint not null,
    repo text not null,
    head_sha text not null,
    app_id bigint not null,
    app_slug text not null,
    status text not null,
    conclusion text not null default '',
    head_branch text not null default '',
    -- latest_check_runs_count holds GitHub's count of a suite's runs, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    latest_check_runs_count integer not null default 0,
    lists_pull_request boolean not null,
    updated_at timestamptz not null,
    -- completed_attempt holds a run attempt, which smallint holds.
    -- squawk-ignore prefer-bigint-over-smallint
    completed_attempt smallint,
    body_omitted boolean not null default false,
    gone boolean not null default false,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null
);

create index ci_check_suites_head on ci_check_suites (lower(repo), head_sha);

create table ci_workflow_runs (
    run_id bigint not null,
    -- run_attempt holds a run attempt, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    check_suite_id bigint not null,
    repo text not null,
    head_sha text not null,
    path text not null,
    event text not null,
    head_branch text not null default '',
    on_default_branch boolean not null default false,
    status text not null,
    conclusion text not null default '',
    run_started_at timestamptz,
    updated_at timestamptz not null,
    first_stored_at timestamptz not null,
    first_delivery_at timestamptz,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null,
    primary key (run_id, run_attempt)
);

create index ci_workflow_runs_suite on ci_workflow_runs (check_suite_id);

-- A head's workflow runs, which the repair's view reads (W2-E4: need 9's quiet check, the head's last
-- delivery).
create index ci_workflow_runs_head on ci_workflow_runs (lower(repo), head_sha);

-- Need 9's heads (plan D7): a merge-group head, or a default-branch push head, stored in the last 30
-- days.
create index ci_workflow_runs_quiet_heads on ci_workflow_runs (first_stored_at)
    where event = 'merge_group' or on_default_branch;

-- Need 10's open attempts (plan D7).
create index ci_workflow_runs_open on ci_workflow_runs (check_suite_id) where status <> 'completed';
