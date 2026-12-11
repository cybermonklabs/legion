-- Retain cancelled work once per staging push so process restarts and repeated
-- observations do not reset or duplicate the third-cancellation count.
-- Rollout: add isolated bot state; older builds do not read it. Apply before
-- stage/land activation and keep production off/print until cutover approval.
create table merge_bot_staging_cancels (
    repo text not null,
    staging uuid not null,
    -- Match the recovery push ordinal, which has no 32-bit protocol limit.
    n bigint not null,
    run bigint not null,
    work text not null,
    observed_at timestamptz not null default now(),
    primary key (repo, staging, n, work)
);
