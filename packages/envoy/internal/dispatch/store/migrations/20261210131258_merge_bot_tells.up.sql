-- census: 20261210131258_merge_bot_tells.census.sql
-- Deduplicate issue comments by repository, pull request, head and staging.
-- The teller commits this row with its comment; a null comment id records a
-- departure whose pull request has no issue.
-- Rollout: add isolated reporting state that older builds ignore. Apply before
-- enabling the staging teller; production remains off/print until cutover approval.
create table merge_bot_tells (
    repo text not null,
    number int not null,
    head text not null,
    staging uuid not null,
    comment_id text,
    told_at timestamptz not null default now(),
    primary key (repo, number, head, staging)
);
