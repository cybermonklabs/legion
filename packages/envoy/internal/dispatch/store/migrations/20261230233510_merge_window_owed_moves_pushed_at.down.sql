-- 20261230233510_merge_window_owed_moves_pushed_at.down.sql
--
-- Drops merge_window_base_moves_owed.uncertain_pushed_at, rewrite_pushed_at and pushed_owed_at and
-- the version row, so the next upgrade adds the columns again. Roll every image back past the
-- release that reads them first: that release parks and repairs owed moves by them. The repair pass
-- then marks every owed move as new, and a list read after a later push of the branch is read again.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.merge_window_base_moves_owed drop column if exists uncertain_pushed_at, drop column if exists rewrite_pushed_at,
  drop column if exists pushed_owed_at;
delete from public.schema_migrations where version = 20261230233510;
