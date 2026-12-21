-- Run by hand, in one transaction: no runner applies a rollback script, and a rollback of the
-- application needs none. Dropping the triggers the server installed takes ACCESS EXCLUSIVE on
-- embeddings until the commit, which waits for every open read and write of embeddings and holds
-- every later one, so it sets a short lock_timeout of its own and is run again until it gets the
-- lock; a vacuum to prevent wraparound on embeddings holds it off for as long as it runs. The
-- function and the table go too, so a server of this release still serving logs a failed install
-- attempt and a failed sweep of the table at each maintenance pass; run it once no such server
-- serves. The version's row of schema_migrations goes as well, so the next boot of a build that
-- holds the migration applies it again and its maintenance pass installs the triggers.
begin;
set local lock_timeout = '500ms';
drop trigger if exists embeddings_write_counts_insert on public.embeddings;
drop trigger if exists embeddings_write_counts_update on public.embeddings;
drop trigger if exists embeddings_write_counts_delete on public.embeddings;
drop function public.embeddings_write_counts_append();
drop table public.embeddings_write_counts;
delete from public.schema_migrations where version = 20261221052946;
commit;
