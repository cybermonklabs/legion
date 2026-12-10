-- census: 20261209125307_merge_bot_staging_pushes.census.sql
-- replaces: 20261209125307_merge_bot_staging_pushes.up.sql sha256:c621035929ff22ce0053a474ea52f8bffaa11043ef625b7610a108344f5efa89
-- Persist each numbered push intent before sending it, then retain its sent time,
-- run identity and retry pairs. Unique refs make repeated sends identifiable.
-- Rollout: add a bot-only table and index without changing existing tables.
-- Apply before stage/land activation; production remains off/print until approval.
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
