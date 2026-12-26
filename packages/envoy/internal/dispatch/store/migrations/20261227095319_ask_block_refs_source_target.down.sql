-- pgmigrate:non-transactional
drop index concurrently if exists public.ask_block_refs_source_target;
