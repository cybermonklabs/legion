-- An accepted report keeps its key for the life of the receipt.
create table workflow_run_report_acceptances (
    key_owner text not null,
    request_key text not null,
    request_digest text not null,
    submitter_session text not null check (submitter_session <> ''),
    receipt_id uuid not null references workflow_run_reports(id) on delete cascade,
    primary key (key_owner, request_key)
);

create index workflow_run_report_acceptances_receipt
    on workflow_run_report_acceptances (receipt_id);

-- Catch an acceptance that commits between the report lookup and key claim.
create function refuse_reclaim_of_run_report_acceptance_key() returns trigger
language plpgsql as $$
begin
    if exists (select 1 from workflow_run_report_acceptances
               where key_owner = new.login and request_key = new.idempotency_key) then
        raise check_violation using constraint = 'workflow_run_report_acceptance_key',
            message = 'this report key already holds a durable acceptance';
    end if;
    return new;
end;
$$;

create trigger workflow_run_report_acceptance_key
    before insert on request_keys for each row
    when (new.method = 'PUT' and new.path ~ '^/api/v2/issues/[^/]+/runs/[^/]+/reports$')
    execute function refuse_reclaim_of_run_report_acceptance_key();
