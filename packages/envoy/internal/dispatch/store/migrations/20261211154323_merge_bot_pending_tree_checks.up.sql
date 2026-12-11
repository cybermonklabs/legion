-- Bound and rotate unfinished, active tree checks without scanning completed
-- history. mergebotstore.Store.UnfinishedTreeChecks reads this order and advances
-- reconciled_at for its selected batch. Store.StartTreeCheck inserts the rows.
-- Store.AdvanceTreeCheck changes state, and Store.RecordTreeReconciled can retire
-- a subject by clearing reconcile_active.
-- Rollout: add an index to bot-only state without changing rows or columns.
-- Apply before land activation. Production stays off/print until cutover approval.
-- This release creates the tree-check table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_tree_checks_pending on merge_bot_tree_checks (repo, reconciled_at nulls first, id)
where reconcile_active and state <> 'done';
