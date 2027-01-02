-- pgmigrate:non-transactional
-- 20270102120004_agent_sessions_person.down.sql
drop index concurrently if exists public.agent_sessions_person;
