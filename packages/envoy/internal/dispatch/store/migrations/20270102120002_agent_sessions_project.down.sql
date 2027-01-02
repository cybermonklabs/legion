-- pgmigrate:non-transactional
-- 20270102120002_agent_sessions_project.down.sql
drop index concurrently if exists public.agent_sessions_project;
