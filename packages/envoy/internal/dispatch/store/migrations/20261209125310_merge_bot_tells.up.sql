-- census: 20261209125310_merge_bot_tells.census.sql
-- replaces: 20261209125310_merge_bot_tells.up.sql sha256:67e3bd86df66b3c8156e453d58fa294b8df41714dab6d7526b23f3d4a8a32750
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
