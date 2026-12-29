-- Keep the range reader until shortened texts have been restored. Run in one transaction.
-- Match saves' table order and release every lock if either is unavailable.
lock table public.artifact_versions in access exclusive mode nowait;
lock table public.document_block_texts in access exclusive mode nowait;
alter table public.document_block_texts drop constraint document_block_texts_shortened_version_fkey;
delete from public.schema_migrations where version = 20261229071435;
