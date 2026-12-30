-- 20261230231500_search_vectors.down.sql
--
-- A server that asks search_vectors_hold() answers no search at a past time without it: put a release
-- before it back first.
drop trigger if exists search_vectors_insert on public.embeddings;
drop trigger if exists search_vectors_update on public.embeddings;
drop trigger if exists search_vectors_delete on public.embeddings;
drop trigger if exists search_vectors_truncate on public.embeddings;
drop function public.search_vectors_nearest_first(text, text, timestamptz, text, public.vector, integer);
drop function public.search_vectors_hold(text, public.vector);
drop function public.search_vectors_fill_batch(integer);
drop function public.search_vectors_follow();
drop function public.search_vectors_sync(text, text);
drop function public.search_vectors_rounded(public.vector);
drop function public.search_vectors_ready();
drop function public.search_vectors_triggers();
drop table public.search_vectors_fill;
drop table public.search_vectors;
