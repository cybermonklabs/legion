-- PostgreSQL keeps one plan of a statement for each connection. A plan made while embedding_queue was near empty reads the
-- whole table, however large it grows, until the table is analyzed. These functions reach the queued windows of one owner
-- through embedding_queue_owner at every size of the queue: the first reads them, the second deletes those whose ids p_kept
-- does not name.

create function public.embedding_queue_windows(p_kind text, p_owner text)
returns table (id text, covers text[], content_hash text)
language sql stable set enable_seqscan = off as $$
  select q.id, q.covers, q.content_hash from public.embedding_queue q
  where q.kind = p_kind and pg_catalog.split_part(q.id, '#', 1) = p_owner
$$;

create function public.embedding_queue_drop_windows(p_kind text, p_owner text, p_kept text[]) returns void
language sql set enable_seqscan = off as $$
  delete from public.embedding_queue q
  where q.kind = p_kind and pg_catalog.split_part(q.id, '#', 1) = p_owner and q.id <> all(p_kept)
$$;
