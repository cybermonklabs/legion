-- pgmigrate:non-transactional
-- Find the document versions whose search words are not built yet, the oldest first.
--
-- A later release stores a version without its words and builds them after the save. Its background step, its search
-- at a past time and its limit on the text that waits all read the versions that wait, so each needs this index to
-- stand before that release runs.
--
-- A file has no words and always has a mime type, and a document never has one. The index does not name markdown:
-- a version whose text is later kept as a difference then changes no index entry.
create index concurrently if not exists artifact_versions_without_words
    on public.artifact_versions (created_at)
    where search is null and mime is null;
