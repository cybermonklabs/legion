-- census: 20261209125308_merge_bot_staging_cancels.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_staging_cancels (
    repo text not null,
    staging uuid not null,
    n int not null,
    run bigint not null,
    work text not null,
    observed_at timestamptz not null default now(),
    primary key (repo, staging, n, work)
);
