set local lock_timeout = '500ms';
-- Only the five kinds meaning_vectors_owner resolves have vectors. The enqueue upserts list
-- project_key on every text change, so the relabel trigger runs only when a value changes; the
-- vector trigger fires on the writes that set a vector or clear one.
create trigger meaning_vectors_insert after insert on public.embeddings
for each row when (new.embedding is not null and new.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part'))
execute function public.meaning_vectors_embedding_insert();
create trigger meaning_vectors_update after update of embedding, model on public.embeddings
for each row when (old.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
  or new.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part'))
execute function public.meaning_vectors_embedding_update();
create trigger meaning_vectors_relabel after update of kind, id, project_key on public.embeddings
for each row when ((old.kind, old.id, old.project_key) is distinct from (new.kind, new.id, new.project_key)
  and (old.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
    or new.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')))
execute function public.meaning_vectors_embedding_update();
create trigger meaning_vectors_delete after delete on public.embeddings
for each row when (old.embedding is not null and old.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part'))
execute function public.meaning_vectors_embedding_delete();
create trigger meaning_vectors_truncate after truncate on public.embeddings
for each statement execute function public.meaning_vectors_embedding_truncate();
