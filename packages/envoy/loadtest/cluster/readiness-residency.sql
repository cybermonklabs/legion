with missing as (
  select x.relname from pg_inherits h join pg_class c on c.oid = h.inhrelid
  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
  join pg_index i on i.indrelid = c.oid join pg_class x on x.oid = i.indexrelid
  join pg_am a on a.oid = x.relam and a.amname = 'hnsw'
  where h.inhparent = 'public.meaning_vectors'::regclass and i.indisvalid and i.indisready and i.indislive
    and not exists (select from public.meaning_vectors_residency r
      join public.meaning_vectors_residency_epochs e on e.epoch = r.epoch
        and e.server_started = pg_postmaster_start_time()
      where r.partition_oid = c.oid and r.partition_filenode = pg_relation_filenode(c.oid)
        and r.graph_oid = x.oid and r.graph_filenode = pg_relation_filenode(x.oid))
)
select case when count(*) = 0 then 'ready' else 'pending:no current-start residency for ' || string_agg(relname, ', ' order by relname) end from missing
