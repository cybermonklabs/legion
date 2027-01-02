-- 20270101210626_merge_window_not_read_since.down.sql
--
-- Roll every image back past the release that reads the column first.
-- Locks: ACCESS EXCLUSIVE on merge_window_passes, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';
alter table public.merge_window_passes drop column not_read_since;
delete from public.schema_migrations where version = 20270101210626;
