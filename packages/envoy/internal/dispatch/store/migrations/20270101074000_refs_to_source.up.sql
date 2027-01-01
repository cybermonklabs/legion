-- pgmigrate:non-transactional
-- Serves every read of the links that end at a node: an issue's references and their counts, the Referenced by list,
-- and the links into a document or a block. The included columns are what those reads take of a link, so they read no
-- row of refs itself. Without it, the links into an issue that thousands of comments mention are spread over
-- thousands of pages of the table.
create index concurrently if not exists refs_to_source on refs (to_kind, to_id collate "C") include (from_kind, from_id, kind, created_at);
