-- pgmigrate:non-transactional
-- 20270102120002_agent_sessions_project.up.sql
--
-- The sessions that belong to a project, read from the index alone.
--
-- It is built concurrently, so no ordinary read or write of agent_sessions waits for the build.
create index concurrently if not exists agent_sessions_project
    on public.agent_sessions (project_key, id) where project_key is not null;
