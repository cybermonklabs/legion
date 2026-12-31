-- 20261231163536_merge_window_code_owners_owed_at.down.sql
--
-- Drops merge_window_repositories.code_owners_owed_at and the version row, so the next upgrade adds
-- the column again. Roll every image back past the release that reads it first: that release's push
-- records and reconcile passes name it. A pass then counts its CODEOWNERS read again while a push
-- that owes the file lands during it, as before the column.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.merge_window_repositories drop column if exists code_owners_owed_at;
delete from public.schema_migrations where version = 20261231163536;
