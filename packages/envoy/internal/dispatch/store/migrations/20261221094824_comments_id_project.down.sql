-- pgmigrate:non-transactional
drop index concurrently if exists public.comments_id_project;
