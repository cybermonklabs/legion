-- This file refuses to run while a shortened block text exists. The hint of its refusal is the
-- statement that restores every one.
-- Run only applied down files in reverse order, in one transaction, with no range-column user.
lock table public.document_block_history, public.document_block_text_store
  in access exclusive mode nowait;
do $$
begin
  if exists (select from public.document_block_texts
    where shortened_version is not null) then
    raise exception 'restore every shortened block text before removing its range'
      using hint = 'update public.document_block_texts b set kept_text = h.text from public.document_block_history h '
        'where b.shortened_version is not null and h.artifact_id = b.artifact_id and h.block_id = b.block_id and h.version = b.version';
  end if;
end $$;
create or replace view public.document_block_history
  (artifact_id, block_id, version, present, text, text_sha256, opening)
  with (security_invoker = on) as
  select artifact_id, block_id, version, kept_text is not null, kept_text,
         encode(sha256(convert_to(kept_text, 'UTF8')), 'hex'), left(kept_text, 300)
  from public.document_block_texts;
drop function public.document_block_history_text(uuid, integer, integer, integer, text);
comment on view public.document_block_text_store is null;
drop table public.document_block_text_compaction;
delete from public.schema_migrations where version = 20261229071434;
