-- census: 20261209125306_merge_bot_stagings.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_stagings (
    repo text not null,
    id uuid not null,
    group_id uuid not null,
    half_of uuid,
    base_sha text not null,
    members jsonb not null,
    sha text,
    tree text,
    commits jsonb not null,
    retried jsonb not null default '[]',
    first_failure jsonb,
    verdict text,
    halves jsonb,
    started_at timestamptz not null default now(),
    ended_at timestamptz,
    refs_deleted_at timestamptz,
    primary key (repo, id)
);

create unique index merge_bot_stagings_in_flight on merge_bot_stagings (repo) where ended_at is null;
create index merge_bot_stagings_started_at on merge_bot_stagings (repo, started_at);
