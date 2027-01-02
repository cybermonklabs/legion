-- 20270101165500_object_pass_finished_at.down.sql
--
-- Roll every image back past the release that reads the column first.
-- Locks: ACCESS EXCLUSIVE on block_index_event_cursors, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
alter table public.block_index_event_cursors drop column object_nodes_finished_at;
delete from public.schema_migrations where version = 20270101165500;
