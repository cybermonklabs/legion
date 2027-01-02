-- 20261230194436_merge_window_owed_moves_uncertain.down.sql
--
-- Drops merge_window_base_moves_owed.uncertain and the version row, so the next upgrade adds the
-- column again. Roll every image back past the release that reads it first: that release parks
-- and repairs owed moves by it. The repair pass then marks every owed move as uncertain.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.merge_window_base_moves_owed drop column if exists uncertain;
delete from public.schema_migrations where version = 20261230194436;
