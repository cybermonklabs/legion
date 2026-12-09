-- census: 20261209125310_merge_bot_tells.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_tells (
    repo text not null,
    number int not null,
    head text not null,
    staging uuid not null,
    comment_id text,
    told_at timestamptz not null default now(),
    primary key (repo, number, head, staging)
);
