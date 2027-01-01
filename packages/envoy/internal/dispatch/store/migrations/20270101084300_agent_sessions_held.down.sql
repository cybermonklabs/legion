-- 20270101084300_agent_sessions_held.down.sql
--
-- Drops agent_sessions.held_count, held_reason and their check, and the version row, so the next
-- upgrade adds them again. Roll every image back past the release that reads them first: its
-- change of held_messages and its lists of sessions name them. The counts that sessions reported
-- are lost, and each session reports its count again at its next start.
--
-- Run it with `PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s' psql -v ON_ERROR_STOP=1
-- --single-transaction -f <file>`, as the login that runs the server's migrations: the 5 s lock
-- timeout bounds its wait for the table's ACCESS EXCLUSIVE lock; a wait past 5 s fails it, changing
-- nothing, and it runs again once the holder ends.
set local lock_timeout = '5s';
alter table public.agent_sessions
    drop constraint if exists agent_sessions_held_check,
    drop column if exists held_count,
    drop column if exists held_reason;
delete from public.schema_migrations where version = 20270101084300;
