-- pgmigrate:non-transactional
-- 20261202100003_text_trees_created_at.up.sql
-- Retention reads this index to find trees older than its age bound. The census still sees the
-- original table; a concurrent build is exempt from the size limit because it does not block
-- ordinary writes. The runner builds the index on the empty replacement made by the rename.
create index concurrently if not exists text_trees_created_at on text_trees (created_at);
