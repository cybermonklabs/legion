-- pgmigrate:non-transactional
drop index concurrently if exists public.comment_block_refs_source_target;
