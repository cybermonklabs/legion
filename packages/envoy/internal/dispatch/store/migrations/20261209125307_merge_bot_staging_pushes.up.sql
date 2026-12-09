-- census: 20261209125307_merge_bot_staging_pushes.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_staging_pushes (
    repo text not null,
    staging uuid not null,
    n int not null,
    ref text not null,
    reason text not null,
    retry jsonb not null default '[]',
    intended_at timestamptz not null default now(),
    sent_at timestamptz,
    run bigint,
    primary key (repo, staging, n)
);

create unique index merge_bot_staging_pushes_ref on merge_bot_staging_pushes (repo, ref);
