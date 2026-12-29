-- Run scripts/rollback-block-texts.sh to restore shortened texts before this file.
-- Run only applied down files in reverse order, in one transaction, with no range-column user.
lock table public.document_block_history, public.document_block_text_store
  in access exclusive mode nowait;
do $$
begin
  if exists (select from public.document_block_texts
    where shortened_version is not null) then
    raise exception 'restore every shortened block text before removing its range';
  end if;
end $$;
create or replace view public.document_block_history
  (artifact_id, block_id, version, present, text, text_sha256, opening)
  with (security_invoker = on) as
  select artifact_id, block_id, version, kept_text is not null, kept_text,
         encode(sha256(convert_to(kept_text, 'UTF8')), 'hex'), left(kept_text, 300)
  from public.document_block_texts;
drop trigger document_block_texts_clear_shortening on public.document_block_texts;
drop function public.document_block_texts_clear_shortening();
drop function public.document_block_history_text(uuid, integer, integer, integer, text);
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
comment on view public.document_block_text_store is null;
drop table public.document_block_text_compaction;
delete from public.schema_migrations where version = 20261229071434;
