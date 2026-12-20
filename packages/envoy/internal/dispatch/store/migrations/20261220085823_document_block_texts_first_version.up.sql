-- pgmigrate:non-transactional
-- The block node's first-version probe reads only these keys. A removal records NULL text;
-- excluding removals lets the probe find the first text without fetching the table row.
create index concurrently if not exists document_block_texts_first_version
    on document_block_texts (artifact_id, block_id, version) where text is not null;
