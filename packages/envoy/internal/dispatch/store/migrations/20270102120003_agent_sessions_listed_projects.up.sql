-- pgmigrate:non-transactional
-- 20270102120003_agent_sessions_listed_projects.up.sql
--
-- The sessions of which a login listed a project.
--
-- It is built concurrently, so no ordinary read or write of agent_sessions waits for the build. The key fill writes this
-- table, so new entries go into the index itself and not into a queue that one write has to empty.
create index concurrently if not exists agent_sessions_listed_projects
    on public.agent_sessions using gin (target_project_keys) with (fastupdate = off);
