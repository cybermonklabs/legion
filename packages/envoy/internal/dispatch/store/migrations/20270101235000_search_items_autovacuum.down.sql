-- 20270101235000_search_items_autovacuum.down.sql
--
-- The rollback an operator runs by hand. Autovacuum judges search_items by the defaults again. It deletes
-- this migration's version row, so the next run of the migrations of a build that holds this one sets the
-- values again.
alter table public.search_items
  reset (autovacuum_vacuum_scale_factor, autovacuum_vacuum_insert_threshold, vacuum_index_cleanup);
delete from public.schema_migrations where version = 20270101235000;
