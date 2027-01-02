-- pgmigrate:non-transactional
-- 20270102120001_session_reached_projects_project.up.sql
--
-- The sessions that reached a project, read from the index alone.
--
-- It is built concurrently, so no ordinary read or write of session_reached_projects waits for the build.
create index concurrently if not exists session_reached_projects_project
    on public.session_reached_projects (project_key, session_id);
