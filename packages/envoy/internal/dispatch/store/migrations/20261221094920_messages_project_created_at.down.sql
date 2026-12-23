-- pgmigrate:non-transactional
drop index concurrently if exists public.messages_project_created_at;
