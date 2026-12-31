-- Run by hand, once no server reads the one keyword list. An image rollback can leave the table and its
-- triggers in place: the reads of earlier releases do not use them, and the table holds at most one
-- note for each row of search_items. Its migration version stays recorded, so a boot does not make the
-- table again: run the up file by hand before a server reads the one keyword list again.
drop trigger if exists search_items_unwritten_insert on public.search_items;
drop trigger if exists search_items_unwritten_update on public.search_items;
drop function if exists public.note_search_items_unwritten();
drop sequence if exists public.search_items_moved;
drop table if exists public.search_items_unwritten;
