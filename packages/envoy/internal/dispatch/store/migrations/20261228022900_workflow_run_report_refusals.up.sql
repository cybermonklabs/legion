-- replaces: 20261228022900_workflow_run_report_refusals.up.sql sha256:d5406b426377eaa375b6ce2f662a3cb2d86dbee3dbc20090bbe15a43ae13cba3
alter table workflow_run_launches add column durable_reports boolean not null default false;

-- Keep the answer to a refused report even after the ordinary request key expires.
create table workflow_run_report_refusals (
    key_owner text not null,
    request_key text not null,
    request_digest text not null,
    issue_key text not null,
    run_id uuid not null,
    launch bigint not null,
    submitter_session text not null check (submitter_session <> ''),
    -- This HTTP status can only be 400 through 499.
    -- squawk-ignore prefer-bigint-over-int
    status integer not null check (status >= 400 and status < 500),
    code text not null check (code <> ''),
    reason text not null check (reason <> ''),
    primary key (key_owner, request_key),
    foreign key (issue_key, run_id, launch)
        references workflow_run_launches (issue_key, run_id, launch) on delete cascade
);

create index workflow_run_report_refusals_launch
    on workflow_run_report_refusals (issue_key, run_id, launch);

-- A refusal can commit after a report looked up the key and before it tries to
-- claim the ordinary key. Guard report claims without changing the ordinary sweep.
create function refuse_reclaim_of_run_report_key() returns trigger
language plpgsql as $$
begin
    if exists (select 1 from workflow_run_report_refusals
               where key_owner = new.login and request_key = new.idempotency_key) then
        raise check_violation using constraint = 'workflow_run_report_refusal_key',
            message = 'this report key already holds a durable refusal';
    end if;
    return new;
end;
$$;

create trigger workflow_run_report_refusal_key
    before insert on request_keys for each row
    when (new.method = 'PUT' and new.path ~ '^/api/v2/issues/[^/]+/runs/[^/]+/reports$')
    execute function refuse_reclaim_of_run_report_key();
