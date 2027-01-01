-- replaces: 20261230061929_workflow_task_return_answers.up.sql sha256:49173264ce29b04a1b395a72c4d3c048e30c7fafb1c771d9ea13e2dab043000c
-- Keep pending CI failures readable beside builds that require a recorded fix.
-- A database that applied the earlier draft also keeps its workflow_task_return_answers
-- table and rows. A fresh installation only installs the pending CI schema here.
alter table workflow_task_ci_failures add column event_cursor bigint;

create table workflow_task_pending_ci_failures (
    issue_key text not null,
    source uuid not null,
    round uuid not null,
    repo text not null,
    head text not null,
    check_id text not null,
    serial bigint not null,
    ci_result_id text,
    log_url text,
    job_name text,
    event_cursor bigint not null,
    primary key (issue_key, source, repo, head, check_id),
    foreign key (issue_key, source) references workflow_task_attempts(issue_key, id) on delete cascade,
    foreign key (issue_key, round) references workflow_task_failure_rounds(issue_key, id) on delete cascade
);

do $$
begin
    if exists (select 1 from pg_roles where rolname = 'dispatch_reader') then
        grant select (issue_key, source, round, repo, head, check_id, serial, ci_result_id,
            log_url, job_name, event_cursor) on public.workflow_task_pending_ci_failures to dispatch_reader;
        grant select (event_cursor) on public.workflow_task_ci_failures to dispatch_reader;
    end if;
end;
$$;
