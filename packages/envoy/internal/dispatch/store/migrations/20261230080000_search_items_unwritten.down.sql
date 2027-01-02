-- Run by hand, once no server reads the one keyword list. An image rollback can leave the table and its
-- triggers in place: the reads of earlier releases do not use them. Only the worker of a release that has
-- the one keyword list clears the notes, so under an earlier one the table keeps a note for each item
-- saved since, of deleted items too. The migration version stays recorded, so a boot does not make the
-- table again: run the up file by hand before a server reads the one keyword list again.
-- Run it again before a deploy that closes the table to requests too: 20270102081633_search_items_unwritten_closed
-- ends with 42P01 where the table is gone.
drop trigger if exists search_items_unwritten_insert on public.search_items;
drop trigger if exists search_items_unwritten_update on public.search_items;
drop function if exists public.note_search_items_unwritten();
drop sequence if exists public.search_items_moved;
drop table if exists public.search_items_unwritten;
