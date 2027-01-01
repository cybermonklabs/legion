-- 20270101041500_search_items_autovacuum.down.sql
--
-- The rollback an operator runs by hand. PostgreSQL waits again until 20% of the rows of search_items are dead
-- before it vacuums the table. It deletes this migration's version row, so the next start of a build that holds the
-- migration sets the value again.
alter table public.search_items reset (autovacuum_vacuum_scale_factor);
delete from public.schema_migrations where version = 20270101041500;
