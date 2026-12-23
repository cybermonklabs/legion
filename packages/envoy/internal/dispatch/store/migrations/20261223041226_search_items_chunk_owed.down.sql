-- 20261223041226_search_items_chunk_owed.down.sql
--
-- The rollback an operator runs by hand. Dropping the trigger takes ACCESS EXCLUSIVE on
-- search_items, which waits for every open reader and writer of it, so it waits at most 500 ms and is
-- run again where it times out. The owed rows the trigger wrote stay, and no build before this one
-- reads them.
set local lock_timeout = '500ms';
drop trigger search_items_chunk_owed on search_items;
drop function search_items_chunk_owed();
drop function search_items_row_lexeme_bound();
