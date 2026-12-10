-- census: 20261210131730_merge_bot_tree_claims.census.sql
create table merge_bot_tree_claims (
    repo text primary key,
    claimed_at timestamptz not null
);
