-- 20270102040013_drop_server_process_excerpts_owed_by_document.up.sql: no release asks this table any more.
--
-- It held which processes take owed excerpts by document.
-- 20270102040008 ended the trigger that wrote it, and every release at or above the rollback floor does what the table said.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '1s';
-- The release of cybermonklabs/legion#20148 stopped using server_process_excerpts_owed_by_document.
-- squawk-ignore ban-drop-table
drop table public.server_process_excerpts_owed_by_document;
