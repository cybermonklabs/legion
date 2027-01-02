-- 20270102060016_drop_embedding_window_states.up.sql: the state of its blocks at which an item's text was last cut into pieces.
--
-- windows_owed_at says which item owes its pieces: on document_block_versions, and on the block state of a comment, a question
-- and a message. Nothing reads the table. It points to no table and none points to it, so the drop locks it alone, and a
-- statement queues behind that lock for a second at most.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '1s';
-- The release of cybermonklabs/legion#20148 stopped using embedding_window_states.
-- squawk-ignore ban-drop-table
drop table public.embedding_window_states;
-- squawk-ignore ban-drop-function
drop function public.embedding_window_states_row_security_stamp();
