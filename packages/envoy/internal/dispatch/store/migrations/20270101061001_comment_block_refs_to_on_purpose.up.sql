-- pgmigrate:non-transactional
-- Serves refs.deliberateLinksInQuery, which GET /api/v2/issues/{key}/reference-summary?mentions=false
-- sends: it finds the links that comments hold, set on purpose, to an issue, its content and its blocks.
-- Without it, that read passes over every mention of an issue that has thousands of them.
create index concurrently if not exists comment_block_refs_to_on_purpose on comment_block_refs (to_kind, to_id collate "C")
    where kind <> 'mentions';
