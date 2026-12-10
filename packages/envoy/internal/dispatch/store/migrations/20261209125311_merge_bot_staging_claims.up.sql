-- census: 20261209125311_merge_bot_staging_claims.census.sql
-- replaces: 20261209125311_merge_bot_staging_claims.up.sql sha256:8bc7eed6e0c039f1f05f104a4650da697b9f455efc03b27763c86df11c5a45f9
-- Pace each repository's staging polls across pods with the database clock.
-- This rate claim is not a correctness lease; conditional staging writes still
-- protect every transition.
-- Rollout: add a bot-only table without altering existing state. Apply before
-- stage/land activation and keep production off/print until cutover approval.
create table merge_bot_staging_claims (
    repo text primary key,
    claimed_at timestamptz not null
);
