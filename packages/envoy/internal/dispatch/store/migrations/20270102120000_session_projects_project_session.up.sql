-- pgmigrate:non-transactional
-- 20270102120000_session_projects_project_session.up.sql
--
-- The sessions that wrote in a project, read from the index alone. A project can have tens of thousands.
--
-- It is built concurrently, so no ordinary read or write of session_projects waits for the build.
create index concurrently if not exists session_projects_project_session
    on public.session_projects (project_key, session_id);
