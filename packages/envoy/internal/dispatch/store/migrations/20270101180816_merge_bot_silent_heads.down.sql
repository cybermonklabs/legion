-- 20270101180816_merge_bot_silent_heads.down.sql
--
-- Drops merge_bot_silent_heads and the version row, so the next upgrade makes the table again. Roll
-- every image back past the release that reads it first: that release's group choice reads the table
-- and its landing writes it. A head that the table held then comes back into the next group.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations.
drop table public.merge_bot_silent_heads;
delete from public.schema_migrations where version = 20270101180816;
