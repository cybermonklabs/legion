-- pgmigrate:non-transactional
drop index concurrently if exists public.write_suggestions_source_ask;
