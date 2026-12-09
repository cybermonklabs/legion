-- census: 20261209125311_merge_bot_staging_claims.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_staging_claims (
    repo text primary key,
    claimed_at timestamptz not null
);
