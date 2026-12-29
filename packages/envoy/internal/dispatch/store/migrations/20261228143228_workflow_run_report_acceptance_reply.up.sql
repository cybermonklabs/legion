alter table workflow_run_report_acceptances add column original_reply bytea;

alter table workflow_run_report_acceptances
    add constraint workflow_run_report_acceptance_original_reply
    check (original_reply is not null) not valid;
