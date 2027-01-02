-- 20270102040000_embeddings_vector_by_function.down.sql
--
-- A server that stores vectors through embeddings_store stores none without it: put a release before it back
-- first. The last statement deletes the migration's version row, so the next upgrade makes the functions again.
drop function public.embeddings_store(text[], text[], text[], text);
drop function public.meaning_vectors_owner_differing(text, text, text[]);
drop function public.meaning_vectors_owner_copy(text, text, text);
delete from schema_migrations where version = 20270102040000;
