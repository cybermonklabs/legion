-- 20270102040009_drop_server_process_rank_lock_order.up.sql: no release asks this table any more.
--
-- It held in which order a process locks the ranks of issues.
-- 20270102040008 ended the trigger that wrote it, and every release at or above the rollback floor does what the table said.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '1s';
-- The release of cybermonklabs/legion#20148 stopped using server_process_rank_lock_order.
-- squawk-ignore ban-drop-table
drop table public.server_process_rank_lock_order;
