-- Store selected plans, child workflow requests, and claims on original tasks.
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

-- A qualified request runs in the claimant's issue while credit stays with the original task.
create table work_task_claims (
    source_issue text not null,
    task_id text not null,
    claimant_issue text not null references issues(key) on delete cascade,
    claimant_run_epoch bigint not null default 1,
    primary key (source_issue, task_id),
    foreign key (source_issue, task_id) references work_tasks(issue_key, task_id) on delete cascade
);

create view live_work_task_claims as
select c.* from work_task_claims c
join issues i on i.key=c.claimant_issue
where i.closed_at is null and i.run_epoch=c.claimant_run_epoch;

alter table work_session_requests add column task_issue_key text references issues(key) on delete cascade;
alter table work_session_requests
    add column owning_issue text generated always as (coalesce(task_issue_key, issue_key)) stored;
create index work_session_requests_owning_task on work_session_requests (owning_issue, task_id);
alter table work_reports add column task_issue_key text references issues(key) on delete cascade;
create index work_reports_original_task on work_reports (task_issue_key, task_id)
    where task_issue_key is not null;

-- Dispatch records a receipt event only when the listener takes the direct cancel reason.
create table work_cancel_messages (
    request_id uuid primary key references work_session_requests(request_id) on delete cascade,
    session_id text not null,
    mode text not null,
    record_revision bigint not null,
    taken boolean not null default false
);
