-- Stores GitHub's answer about a reported task commit in a protected merge.
-- The final pull request head and the protected merge identify the delivery judged by that answer.
-- An unanswered or failed comparison leaves no row. A prior build can continue without this table.

create table workflow_merge_inclusions (
    repo text not null,
    reported_sha text not null,
    head_sha text not null,
    merge_sha text not null,
    included boolean not null,
    primary key (repo, reported_sha, head_sha, merge_sha)
);
