-- pgmigrate:non-transactional
-- Serves the reads that refs_to_source serves, over the links that the blocks of comments hold. The comment's id as
-- text lets a mention of a comment find the block that holds the same link.
create index concurrently if not exists comment_block_refs_to_source on comment_block_refs (to_kind, to_id collate "C", (comment_id::text))
    include (comment_id, block_id, kind, created_at);
