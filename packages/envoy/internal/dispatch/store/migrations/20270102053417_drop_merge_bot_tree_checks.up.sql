-- 20270102053417_drop_merge_bot_tree_checks.up.sql
--
-- The merge bot took its choice which jobs to run from this table.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
-- legion-envoy-v90.0.0 stopped using merge_bot_tree_checks.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_tree_checks;
