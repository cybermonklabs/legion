-- A pull request can supply work to one original task across selections and replacements.
create table workflow_task_pull_requests (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    issue_key text not null references issues(key) on delete cascade,
    task_key text not null,
    original_author text,
    original_branch text,
    primary key (repo, number)
);

create index workflow_task_pull_requests_issue on workflow_task_pull_requests (issue_key);

alter table pull_request_heads
    add column verified_head_repository text,
    add column verified_repository_head_sha text,
    add column verified_repository_event_at timestamptz,
    add column pull_request_author text;
