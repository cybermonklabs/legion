set local lock_timeout = '500ms';
lock table workflow_run_report_acceptances, workflow_run_report_refusals in access exclusive mode nowait;
alter table workflow_run_report_acceptances
    add column submission_digest bytea,
    add constraint workflow_report_acceptance_digest_size check (octet_length(submission_digest) = 32) not valid;

alter table workflow_run_report_refusals
    add column submission_digest bytea,
    add constraint workflow_report_refusal_digest_size check (octet_length(submission_digest) = 32) not valid;

create table workflow_run_report_notices (
    key_owner text not null,
    request_key text not null,
    pending boolean not null,
    issue_key text not null,
    recipient_issue_key text not null,
    run_id uuid not null,
    launch bigint not null,
    submitter_session text not null,
    submission_digest bytea not null check (octet_length(submission_digest) = 32),
    after_receipt uuid,
    code text not null,
    reason text not null,
    due_at timestamptz,
    settled_at timestamptz,
    primary key (key_owner, request_key, pending),
    foreign key (issue_key, run_id, launch) references workflow_run_launches (issue_key, run_id, launch) on delete cascade
);

create index workflow_run_report_notices_due on workflow_run_report_notices (due_at)
    where not pending and settled_at is null;

create index workflow_run_report_pending_submission on workflow_run_report_notices (issue_key, run_id, launch, after_receipt)
    where pending and settled_at is null;
