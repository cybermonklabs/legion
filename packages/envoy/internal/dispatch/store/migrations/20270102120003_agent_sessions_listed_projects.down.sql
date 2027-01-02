-- pgmigrate:non-transactional
-- 20270102120003_agent_sessions_listed_projects.down.sql
drop index concurrently if exists public.agent_sessions_listed_projects;
