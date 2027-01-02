-- Recreate the key and range check NOT VALID without a scan. PostgreSQL cannot undo validation.
-- Run in one transaction. Match saves' table order and acquire both locks without waiting.
lock table public.artifact_versions in access exclusive mode nowait;
lock table public.document_block_texts in access exclusive mode nowait;
alter table public.document_block_texts drop constraint document_block_texts_shortened_version_fkey;
alter table public.document_block_texts
  add constraint document_block_texts_shortened_version_fkey
  foreign key (artifact_id, shortened_version)
  references public.artifact_versions (artifact_id, number)
  deferrable initially deferred not valid;
alter table public.document_block_texts
  drop constraint document_block_texts_shortening_complete,
  add constraint document_block_texts_shortening_complete check (
    num_nonnulls(shortened_offset, shortened_length, shortened_sha256, shortened_opening, shortened_version) in (0, 5)
    and (shortened_version is null or kept_text is null)) not valid;
delete from public.schema_migrations where version = 20261229071436;
