-- Run after the down files of the later block text migrations, in one transaction with them.
lock table public.document_block_texts in access exclusive mode nowait;
drop trigger document_block_texts_clear_shortening on public.document_block_texts;
drop function public.document_block_texts_clear_shortening();
alter table public.document_block_texts
  drop constraint if exists document_block_texts_rollback_whole,
  drop constraint document_block_texts_shortening_complete;
alter table public.document_block_texts
  drop column shortened_offset,
  drop column shortened_length,
  drop column shortened_sha256,
  drop column shortened_opening,
  drop column shortened_version;
alter table public.document_block_texts rename column kept_text to text;
comment on table public.document_block_texts is null;
delete from public.schema_migrations where version = 20261229071433;
