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

create table workflow_task_return_answers (
    issue_key text not null references issues(key) on delete cascade,
    request_id uuid not null,
    task_key text not null,
    team_project text not null,
    decision jsonb not null,
    primary key (issue_key, request_id)
);

do $$
begin
    if exists (select 1 from pg_roles where rolname = 'dispatch_reader') then
        grant select (issue_key, source, round, repo, head, check_id, serial, ci_result_id,
            log_url, job_name, event_cursor) on public.workflow_task_pending_ci_failures to dispatch_reader;
        grant select (issue_key, request_id, task_key, team_project, decision)
            on public.workflow_task_return_answers to dispatch_reader;
        grant select (event_cursor) on public.workflow_task_ci_failures to dispatch_reader;
    end if;
end;
$$;
