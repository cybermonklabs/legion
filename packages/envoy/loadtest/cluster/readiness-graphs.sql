with rule as (
  -- The server's change to give a hidden project (store.HiddenProjectSQL) no partition left no mark in the schema.
  -- This migration of the links between images came to the server with it, and no supported image lies between the two.
  select exists (select from public.schema_migrations where version = 20261229064000) as hides
), named as (
  select p.key, public.meaning_vectors_partition_name(p.key) as partition, rule.hides,
    rule.hides and (p.visibility = 'private' or coalesce((select latest.state <> 'cancelled'
      from public.project_privacy_preparations latest where latest.project_key = p.key
      order by latest.revision desc limit 1), false)) as hidden
  from public.projects p cross join rule
), parts as (
  select c.oid, c.relnamespace, c.relname, n.key, n.hidden from pg_inherits h
  join pg_class c on c.oid = h.inhrelid
  join named n on c.relname = n.partition
  where h.inhparent = 'public.meaning_vectors'::regclass
), suffixes as (
  select unnest(case when exists (select from pg_attribute where attrelid = 'public.meaning_vectors'::regclass
    and attname = 'document_bits' and not attisdropped)
    then array['_issue_hnsw', '_ask_hnsw', '_message_hnsw', '_document_hnsw', '_comment_hnsw']
    else array['_hnsw'] end) as suffix
), missing as (
  select c.relname || s.suffix as name from parts c cross join suffixes s
  where not c.hidden and not exists (select from pg_class x join pg_index i on i.indexrelid = x.oid
    where x.relnamespace = c.relnamespace and x.relname = c.relname || s.suffix and i.indrelid = c.oid
      and i.indisvalid and i.indisready and i.indislive)
  union
  select n.key || case when n.hides then ' has no partition (this server gives one to each project that is not private)'
    else ' has no partition (this server gives one to each project)' end
  from named n where not n.hidden and not exists (select from parts c where c.relname = n.partition)
  union
  select c.key || ' still has its partition (this server takes it from a private project)' from parts c where c.hidden
  union
  select x.relname from parts c join pg_index i on i.indrelid = c.oid join pg_class x on x.oid = i.indexrelid
  where not c.hidden and not (i.indisvalid and i.indisready and i.indislive)
)
select case when count(*) = 0 then 'ready' else 'pending:' || string_agg(name, ', ' order by name) end from missing
