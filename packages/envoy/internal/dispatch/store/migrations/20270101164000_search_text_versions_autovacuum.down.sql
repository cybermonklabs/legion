-- 20270101164000_search_text_versions_autovacuum.down.sql
--
-- The rollback an operator runs by hand. Autovacuum judges search_text_versions by the default shares
-- again. It deletes this migration's version row, so the next start of a build that holds the migration
-- sets the shares again.
alter table public.search_text_versions
  reset (autovacuum_vacuum_scale_factor, autovacuum_vacuum_insert_scale_factor);
delete from public.schema_migrations where version = 20270101164000;
