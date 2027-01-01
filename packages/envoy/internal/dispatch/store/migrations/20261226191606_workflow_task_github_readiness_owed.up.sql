-- Keep a window observation owed until a native check settler reads it.
create table workflow_task_github_readiness_owed (
    issue_key text not null references issues(key) on delete cascade,
    repository text not null,
    -- Pull request numbers already use integer in pull_request_heads.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    basis jsonb not null,
    pending boolean not null,
    primary key (issue_key, repository, number)
);

create index workflow_task_github_readiness_pending
    on workflow_task_github_readiness_owed (issue_key) where pending;
