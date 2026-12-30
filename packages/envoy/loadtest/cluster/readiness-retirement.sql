with retired as (
  select x.relname as name from pg_index i join pg_class x on x.oid = i.indexrelid
  where (i.indrelid = to_regclass('public.embeddings') and x.relname = 'embeddings_cosine')
    or (i.indrelid = to_regclass('public.user_threads') and x.relname in ('user_threads_unread', 'user_threads_dismissed')
      and exists (select from pg_index replacement join pg_class rx on rx.oid = replacement.indexrelid
        where replacement.indrelid = i.indrelid and rx.relname = x.relname || '_covering'
          and replacement.indisvalid and replacement.indisready and replacement.indislive))
  union
  select x.relname from pg_inherits h join pg_class c on c.oid = h.inhrelid
  join pg_index i on i.indrelid = c.oid join pg_class x on x.oid = i.indexrelid
  where h.inhparent = to_regclass('public.meaning_vectors') and x.relname = c.relname || '_hnsw'
    and exists (select from pg_attribute where attrelid = h.inhparent and attname = 'document_bits' and not attisdropped)
)
select case when count(*) = 0 then 'ready' else 'pending:retired indexes still stand: ' || string_agg(name, ', ' order by name) end from retired
