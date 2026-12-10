-- census: 20261209125306_merge_bot_stagings.census.sql
-- replaces: 20261209125306_merge_bot_stagings.up.sql sha256:921830fd1cf6d77b5634dbf1075d0c726d85ab37d539c8ea18a4440e70d4b6cd
-- Persist each staging's members, build, retry context and terminal verdict so a
-- replacement process resumes the same group. The partial unique index permits
-- only one in-flight staging per repository.
-- Rollout: create bot-only state and indexes; older builds ignore them. Apply
-- before stage/land activation and keep production off/print until cutover approval.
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
