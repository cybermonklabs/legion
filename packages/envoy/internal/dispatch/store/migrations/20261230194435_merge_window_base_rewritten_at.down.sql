-- 20261230194435_merge_window_base_rewritten_at.down.sql
--
-- Drops merge_window_base_force_pushes.rewritten_at and the version row, so the next upgrade adds
-- the column again. Roll every image back past the release that reads it first: that release's
-- marks and reads of the window's file lists name it. Lists that a confirmed rewrite dropped then
-- wait for the catch-up allowance again where an uncertain move followed the rewrite.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.merge_window_base_force_pushes drop column if exists rewritten_at;
delete from public.schema_migrations where version = 20261230194435;
