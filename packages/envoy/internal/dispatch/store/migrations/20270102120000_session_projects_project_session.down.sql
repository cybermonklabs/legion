-- pgmigrate:non-transactional
-- 20270102120000_session_projects_project_session.down.sql
drop index concurrently if exists public.session_projects_project_session;
