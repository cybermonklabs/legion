-- When the merge bot deleted the branches a tree check's CI starts pushed. A done or retired check
-- with CI starts and no deletion yet keeps its deletion pending, so a staging-worker outage at the
-- check's end leaves no branch behind for good: a later tree step deletes it
-- (mergebotstore.Store.TreeChecksWithRefsToDelete and RecordTreeRefsDeleted).
-- Rollout: a new nullable column and an index on bot-only state. Only stage, drain and land write
-- tree checks, and production keeps the bot off or in print mode until the owner's cutover, so the
-- table holds no rows to index.
alter table merge_bot_tree_checks add column refs_deleted_at timestamptz;

-- squawk-ignore require-concurrent-index-creation
create index merge_bot_tree_checks_refs_to_delete on merge_bot_tree_checks (repo, id)
    where ci_sends > 0 and refs_deleted_at is null and (state = 'done' or not reconcile_active);
