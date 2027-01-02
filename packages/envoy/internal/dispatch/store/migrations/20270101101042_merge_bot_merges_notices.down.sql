-- 20270101101042_merge_bot_merges_notices.down.sql
--
-- Drops merge_bot_merges.notice_issues and merge_bot_merges.refused_notices, and the version row, so
-- the next upgrade adds the columns again. Roll every image back past the release that reads them
-- first: that release's intent of a merge writes notice_issues, and its tell reads both. An untold
-- merge notice then tells its staged claim, and the words of each refused merge notice are gone.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.merge_bot_merges drop column notice_issues, drop column refused_notices;
delete from public.schema_migrations where version = 20270101101042;
