-- Bind the merge gate's forward-merge proof to the attributed pull request and default base it read.
create table workflow_task_forward_merges (
    issue_key text not null references issues (key) on delete cascade,
    repo text not null,
    number integer not null,
    head_sha text not null,
    base_sha text not null,
    earlier_sha text not null,
    primary key (issue_key, repo, number, head_sha, base_sha, earlier_sha)
);
