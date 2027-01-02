-- 20270102060010_drop_server_process_keyword_spec_vectors.up.sql: no release asks this table any more.
--
-- It held which form of the specification's words a process reads.
-- 20270102060008 ended the trigger that wrote it, and every release at or above the rollback floor does what the table said.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '1s';
-- The release of cybermonklabs/legion#20148 stopped using server_process_keyword_spec_vectors.
-- squawk-ignore ban-drop-table
drop table public.server_process_keyword_spec_vectors;
