-- pgmigrate:statement-timeout 20m
-- 20261229071436_document_block_text_validate_key.up.sql
--
-- Validate the key and range check without holding back saves for either heap scan.
-- The 20-minute timeout bounds each validation statement separately.
-- At first application all range columns are empty; cancellation leaves both NOT VALID.
alter table public.document_block_texts
  validate constraint document_block_texts_shortened_version_fkey;
alter table public.document_block_texts
  validate constraint document_block_texts_shortening_complete;
