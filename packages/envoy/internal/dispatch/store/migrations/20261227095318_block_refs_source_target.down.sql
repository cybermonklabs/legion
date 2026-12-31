-- pgmigrate:non-transactional
drop index concurrently if exists public.block_refs_source_target;
