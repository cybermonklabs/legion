-- 20270102040014_drop_server_process_mergeable_barriers.up.sql: no release asks this table any more.
--
-- It held before which time a reading of whether a pull request can merge is too old for a process.
-- 20270102040008 ended the trigger that wrote it, and every release at or above the rollback floor does what the table said.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '1s';
-- The release of cybermonklabs/legion#20148 stopped using server_process_mergeable_barriers.
-- squawk-ignore ban-drop-table
drop table public.server_process_mergeable_barriers;
