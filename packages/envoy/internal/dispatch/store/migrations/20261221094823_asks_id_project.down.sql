-- pgmigrate:non-transactional
drop index concurrently if exists public.asks_id_project;
