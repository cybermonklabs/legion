-- Keep defect evidence on the issue after close and across a change of custodian.
create table issue_defects (
    defect_id uuid primary key,
    issue_key text not null references issues(key) on delete cascade,
    task_id text,
    check_id text,
    reporter jsonb not null,
    summary text not null,
    evidence_link text not null,
    state text not null default 'open',
    withdraw_reason text,
    run_epoch bigint not null,
    recorded_at timestamptz not null default clock_timestamp(),
    withdrawn_at timestamptz,
    legacy_source text,
    legacy_project text,
    legacy_id bigint,
    legacy_merged_at timestamptz,
    unique (legacy_source, legacy_project, legacy_id)
);

create index issue_defects_issue_state on issue_defects(issue_key, state, defect_id);

alter table work_session_requests add column post_plan_role text;
