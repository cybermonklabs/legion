-- census: 20261210131412_merge_bot_staging_claims.census.sql
-- Pace each repository's staging polls across pods with the database clock.
-- This rate claim is not a correctness lease; conditional staging writes still
-- protect every transition.
-- Rollout: add a bot-only table without altering existing state. Apply before
-- stage/land activation and keep production off/print until cutover approval.
create table merge_bot_staging_claims (
    repo text primary key,
    claimed_at timestamptz not null
);
