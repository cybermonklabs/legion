-- A GitHub push establishes the current CI subject of an issue's task branch.
-- Keep a deletion's time even when the ref no longer has a head, so a replay
-- of the earlier push cannot recreate a CI subject.
-- Roll back the image alone. The old image ignores the table and index.
create table check_states_task_branch_heads (
    issue_key text not null references issues(key) on delete cascade,
    repo text not null,
    branch text not null,
    head_sha text not null,
    pushed_at timestamptz not null,
    primary key (issue_key, repo, branch)
);

create index check_states_task_branch_commit
    on check_states_task_branch_heads (repo, head_sha) where head_sha <> '';
