-- pgmigrate:non-transactional
drop index concurrently if exists public.comments_project_created_at;
