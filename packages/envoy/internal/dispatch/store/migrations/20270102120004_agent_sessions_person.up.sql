-- pgmigrate:non-transactional
-- 20270102120004_agent_sessions_person.up.sql
--
-- The sessions that one person's logins alone used, read from the index alone.
--
-- It is built concurrently, so no ordinary read or write of agent_sessions waits for the build.
create index concurrently if not exists agent_sessions_person
    on public.agent_sessions (person, id) where person is not null;
