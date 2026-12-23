-- pgmigrate:non-transactional
drop index concurrently if exists public.asks_project_created_at;
