-- pgmigrate:non-transactional
-- 20270102120001_session_reached_projects_project.down.sql
drop index concurrently if exists public.session_reached_projects_project;
