-- Keep a child workflow's report attached to the original parent task.
create table work_plans (
    issue_key text primary key references work_records(issue_key) on delete cascade,
    plan_revision bigint not null,
    source text not null,
    document_ref jsonb,
    roles jsonb not null,
    tasks jsonb not null
);

alter table work_session_requests
    add column sub_owner_issue text references issues(key) on delete set null;

create index work_session_requests_sub_owner
    on work_session_requests (sub_owner_issue, issue_key, task_id)
    where sub_owner_issue is not null;

alter table work_reports alter column session_attempt drop not null;
create unique index work_reports_one_sub_owner_report
    on work_reports (issue_key, session_request_id) where session_attempt is null;

-- A qualified request runs in the claimant's issue while credit stays with the original task.
create table work_task_claims (
    source_issue text not null,
    task_id text not null,
    claimant_issue text not null references issues(key) on delete cascade,
    primary key (source_issue, task_id),
    foreign key (source_issue, task_id) references work_tasks(issue_key, task_id) on delete cascade
);

alter table work_session_requests add column task_issue_key text references issues(key) on delete cascade;
alter table work_reports add column task_issue_key text references issues(key) on delete cascade;
create index work_reports_original_task on work_reports (task_issue_key, task_id)
    where task_issue_key is not null;
