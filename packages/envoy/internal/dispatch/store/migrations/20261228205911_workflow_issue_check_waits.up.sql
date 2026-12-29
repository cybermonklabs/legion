set local statement_timeout = '1s';
set local lock_timeout = '500ms';

create table workflow_issue_check_waits (
    issue_key text not null references issues(key) on delete cascade,
    id uuid not null,
    declaration_event bigint not null,
    session text not null,
    claim text not null,
    generation bigint not null check (generation > 0),
    waiting_on text not null,
    wake_at timestamptz not null,
    check_artifact uuid not null references artifacts(id) on delete cascade,
    verification_version integer not null,
    check_block text not null,
    check_version integer not null,
    check_sha256 text not null,
    repo text not null,
    pull integer not null check (pull > 0),
    repository_id bigint not null,
    pull_request_id bigint not null,
    merge_sha text not null,
    result_source bigint,
    deadline_receipt bigint,
    result_receipt bigint,
    ended_at timestamptz,
    superseded boolean not null default false,
    primary key (issue_key, id),
    unique (issue_key, declaration_event)
);

create unique index workflow_issue_check_wait_current
    on workflow_issue_check_waits (issue_key, check_artifact, check_block, repo, pull, merge_sha)
    where not superseded and result_receipt is null;
