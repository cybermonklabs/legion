with parts as (
  select c.oid, c.relnamespace, c.relname from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  where h.inhparent = 'public.meaning_vectors'::regclass
), suffixes as (
  select unnest(case when exists (select from pg_attribute where attrelid = 'public.meaning_vectors'::regclass
    and attname = 'document_bits' and not attisdropped)
    then array['_issue_hnsw', '_ask_hnsw', '_message_hnsw', '_document_hnsw', '_comment_hnsw']
    else array['_hnsw'] end) as suffix
), missing as (
  select c.relname || s.suffix as name from parts c cross join suffixes s
  where not exists (select from pg_class x join pg_index i on i.indexrelid = x.oid
    where x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix and i.indrelid = c.oid
      and i.indisvalid and i.indisready and i.indislive)
  union
  select p.key || ':missing partition' from public.projects p where not exists
    (select from parts c where c.relname = public.meaning_vectors_partition_name(p.key))
  union
  select x.relname from parts c join pg_index i on i.indrelid = c.oid join pg_class x on x.oid = i.indexrelid
  where not (i.indisvalid and i.indisready and i.indislive)
)
select case when count(*) = 0 then 'ready' else 'pending:' || string_agg(name, ', ' order by name) end from missing
