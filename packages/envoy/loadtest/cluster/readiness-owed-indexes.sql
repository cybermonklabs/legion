with declared as (
  select d.schema || '.' || d.index_name || ' on ' || d.table_name || case when i.indexrelid is null then ' is missing'
    when d.unique_build and not i.indisunique then ' is not unique'
    else ' is invalid, or its build still runs' end as name
  from public.index_build_declarations d
  left join pg_namespace n on n.nspname = d.schema
  left join pg_class t on t.relnamespace = n.oid and t.relname = d.table_name
  left join (pg_index i join pg_class x on x.oid = i.indexrelid) on i.indrelid = t.oid and x.relname = d.index_name
  where not coalesce(i.indisvalid and i.indisready and i.indislive and (i.indisunique or not d.unique_build), false)
  union all
  -- The server's job also builds an index that no row declares, as one dropped by hand, and holds this key (OWEDIDXB) while it builds.
  select 'a session holds the owed index build''s advisory lock' where exists (select from pg_locks l
    join pg_database b on b.oid = l.database and b.datname = current_database()
    where l.locktype = 'advisory' and l.objsubid = 1 and l.granted
      and (l.classid::bigint << 32 | l.objid::bigint) = x'4F57454449445842'::bigint)
)
select case when count(*) = 0 then 'ready' else 'pending:' || string_agg(name, ', ' order by name) end from declared
