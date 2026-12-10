-- census: 20261210131730_merge_bot_tree_claims.census.sql
-- Persist one database-time rate claim per repository for the land-mode loop.
-- mergebotstore.Store.ClaimTreeStep reads and conditionally writes claimed_at.
-- mergebot.Bot.Step calls it before treeStep. This paces pods without holding a
-- connection or correctness lease while they read GitHub.
-- Rollout: create bot-only state that older builds ignore. Apply before land
-- activation. Production stays off/print until cutover approval.
create table merge_bot_tree_claims (
    repo text primary key,
    claimed_at timestamptz not null
);
