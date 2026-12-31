-- 20261230065220_document_blocks_owe_asks_owner.up.sql - three triggers of document_blocks run as their owner again.
--
-- 20261229080236 gives them their owner's rights. A database that runs the files in the order of their names replaces
-- them after that, in 20261230065219, and create or replace function takes those rights away. With the caller's rights
-- they would owe no question that the writer cannot see. The file changes functions alone and locks no table.
alter function public.document_blocks_owe_asks_added() security definer;
alter function public.document_blocks_owe_asks_added() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.document_blocks_owe_asks_added() from public;
alter function public.document_blocks_owe_asks_gone() security definer;
alter function public.document_blocks_owe_asks_gone() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.document_blocks_owe_asks_gone() from public;
alter function public.document_blocks_owe_asks_moved() security definer;
alter function public.document_blocks_owe_asks_moved() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.document_blocks_owe_asks_moved() from public;
