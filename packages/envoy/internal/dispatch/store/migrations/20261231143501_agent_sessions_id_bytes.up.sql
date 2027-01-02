-- pgmigrate:non-transactional
-- 20261231143501_agent_sessions_id_bytes.up.sql
--
-- The index behind the read of which agents of a list a caller sees (access.RosterSessionsSQL):
-- the row of each of the sessions, with its project and its credential's projects.
-- It holds the ids by their bytes, goes out before the read that needs it, and is built
-- `concurrently`, each for the reason that 20261231143500 gives.
create index concurrently if not exists agent_sessions_id_bytes
    on public.agent_sessions (id collate "C");
