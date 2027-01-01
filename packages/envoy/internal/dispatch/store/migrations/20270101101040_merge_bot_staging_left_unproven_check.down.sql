-- 20270101101040_merge_bot_staging_left_unproven_check.down.sql
--
-- Drops merge_bot_staging_left.unproven_check and the version row, so the next upgrade adds the
-- column again. Roll every image back past the release that reads it first: that release's landing
-- writes it and its tell reads it. A departure for an unproven check of its issue is then told as a
-- failed test.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.merge_bot_staging_left drop column unproven_check;
delete from public.schema_migrations where version = 20270101101040;
