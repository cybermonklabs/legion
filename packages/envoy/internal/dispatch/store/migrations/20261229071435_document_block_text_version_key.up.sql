-- 20261229071435_document_block_text_version_key.up.sql
--
-- A shortened row needs its version until the document goes. Deferring the key lets the document
-- deletion remove versions before its cascade removes block texts. No old row is scanned here.
-- The lock order follows saves. Each wait is at most 250 ms, so a save queued on artifact_versions
-- waits at most 500 ms plus the catalog change. A failed attempt releases both before retrying.
set local lock_timeout = '250ms';
lock table public.artifact_versions in share row exclusive mode;
lock table public.document_block_texts in share row exclusive mode;
alter table public.document_block_texts
  add constraint document_block_texts_shortened_version_fkey
  foreign key (artifact_id, shortened_version)
  references public.artifact_versions (artifact_id, number)
  deferrable initially deferred not valid;
