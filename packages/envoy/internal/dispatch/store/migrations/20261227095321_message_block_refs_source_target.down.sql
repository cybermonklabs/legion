-- pgmigrate:non-transactional
drop index concurrently if exists public.message_block_refs_source_target;
