-- pgmigrate:non-transactional
-- 20261231143501_agent_sessions_id_bytes.up.sql
--
-- The index behind the read of which agents of a list a caller sees (access.RosterSessionsSQL):
-- the row of each of the sessions, with its project and its credential's projects.
-- It holds the ids by their bytes. The database's collation makes each comparison slower, and that
-- read makes several for each id of a list that can hold tens of thousands.
--
-- It goes out one release before the form of that read that compares by bytes, which needs it:
-- without it that form compares each row of the table with each id of the list. On a database whose
-- table is larger than the run builds in place, the run records the build as owed, and the
-- background job of a process whose roles include `worker` builds it once the process serves
-- (store/background-index-builds.md).
--
-- It is built `concurrently`, outside the runner's transaction, so no write of the table waits.
create index concurrently if not exists agent_sessions_id_bytes
    on public.agent_sessions (id collate "C");
