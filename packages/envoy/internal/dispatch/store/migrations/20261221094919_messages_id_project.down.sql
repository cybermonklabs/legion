-- pgmigrate:non-transactional
drop index concurrently if exists public.messages_id_project;
