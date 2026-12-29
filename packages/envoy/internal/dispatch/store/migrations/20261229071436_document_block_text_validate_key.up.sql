-- pgmigrate:statement-timeout 20m
-- 20261229071436_document_block_text_validate_key.up.sql
--
-- Validate separately from adding the key, so no save waits for the heap scan. The scan reads the
-- whole heap, including inline short texts, but does not fetch long texts from TOAST. The scan's
-- time on production's shape is not measured. At first application all range columns are empty.
-- If cancelled, this transaction rolls back: the key stays NOT VALID, this version stays absent,
-- and the release already serving continues. The next migration run repeats the validation.
alter table public.document_block_texts
  validate constraint document_block_texts_shortened_version_fkey;
