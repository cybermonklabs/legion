set local lock_timeout = '500ms';
create trigger meaning_vectors_insert after insert on public.embeddings
for each row execute function public.meaning_vectors_embedding_insert();
create trigger meaning_vectors_update after update of kind, id, embedding, model, project_key on public.embeddings
for each row execute function public.meaning_vectors_embedding_update();
create trigger meaning_vectors_delete after delete on public.embeddings
for each row execute function public.meaning_vectors_embedding_delete();
create trigger meaning_vectors_truncate after truncate on public.embeddings
for each statement execute function public.meaning_vectors_embedding_truncate();
