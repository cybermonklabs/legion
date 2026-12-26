-- Preserve the repository and pull IDs from the same GitHub observation and bind them at report acceptance.
-- Earlier writers leave pull_identity_checked false so reads can resolve their receipts after a refresh.

alter table pull_request_heads
    add column pull_repository_id bigint,
    add column pull_request_id bigint;

alter table workflow_run_reports
    add column pull_repository_id bigint,
    add column pull_request_id bigint,
    add column pull_identity_checked boolean not null default false,
    add constraint workflow_run_reports_pull_identity_pair
        check ((pull_repository_id is null) = (pull_request_id is null)) not valid;

-- This release creates the table, so the primary key is rebuilt before serving writes to it.
alter table workflow_merge_inclusions
    add column accepted_attempt uuid not null default '00000000-0000-0000-0000-000000000000',
    add column repository_id bigint not null default 0,
    add column pull_number bigint not null default 0,
    add column accepted_report uuid not null default '00000000-0000-0000-0000-000000000000',
    add column pull_request_id bigint not null default 0,
    -- squawk-ignore ban-drop-constraint
    drop constraint workflow_merge_inclusions_pkey,
    -- squawk-ignore adding-serial-primary-key-field
    add primary key (repo, reported_sha, head_sha, merge_sha, accepted_attempt, repository_id, pull_number, accepted_report, pull_request_id);
