-- PostgreSQL keeps one plan of a statement for each connection. A plan made while embedding_queue was near empty reads the
-- whole table, however large it grows, until the table is analyzed. These two functions reach the queued windows of one
-- owner through embedding_queue_owner at every size of the queue: embedding_queue_windows reads them, and
-- embedding_windows_dequeue deletes those that p_kept does not name.
--
-- embedding_queue_windows keeps its caller's rights, because it answers its caller the rows.

create function public.embedding_queue_windows(p_kind text, p_owner text)
returns table (id text, covers text[], content_hash text)
language sql stable set enable_seqscan = off as $$
  select q.id, q.covers, q.content_hash from public.embedding_queue q
  where q.kind = p_kind and pg_catalog.split_part(q.id, '#', 1) = p_owner
$$;
revoke execute on function public.embedding_queue_windows(text, text) from public;
grant execute on function public.embedding_queue_windows(text, text) to dispatch_app;

alter function public.embedding_windows_dequeue(text, text, text[]) set enable_seqscan = off;
