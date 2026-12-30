\set ON_ERROR_STOP 1
-- One line for each object of the schema public and each part of it, by its definition and not by its place or number: what a database is, whichever way it came there. The option pg_attver is left out: the server puts it on each column that it makes, with a number of that moment.
with r as (select c.oid, c.relname, c.relkind, c.reloptions, c.relpersistence, c.relrowsecurity, c.relreplident from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and not exists (select from pg_depend d where d.objid = c.oid and d.deptype = 'e'))
select format('relation %s %s %s %s %s %s', relname, relkind, coalesce(array_to_string(reloptions, ','), '-'), relpersistence, relrowsecurity, relreplident) from r
union all select format('column %s %s %s %s null %s identity %s generated %s storage %s compression %s statistics %s collation %s options %s', r.relname, a.attname, format_type(a.atttypid, a.atttypmod), coalesce(pg_get_expr(d.adbin, d.adrelid), '-'), not a.attnotnull, a.attidentity, a.attgenerated, a.attstorage, a.attcompression, coalesce(a.attstattarget, -1), a.attcollation::regcollation, coalesce((select string_agg(o, ',' order by o) from unnest(a.attoptions) o where o not like 'pg_attver=%'), '-'))
  from r join pg_attribute a on a.attrelid = r.oid and a.attnum > 0 and not a.attisdropped left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum where r.relkind in ('r', 'p', 'v', 'm')
union all select format('constraint %s %s %s', r.relname, k.conname, pg_get_constraintdef(k.oid)) from r join pg_constraint k on k.conrelid = r.oid
union all select format('index %s valid %s', pg_get_indexdef(i.indexrelid), i.indisvalid) from r join pg_index i on i.indexrelid = r.oid
union all select format('trigger %s %s', pg_get_triggerdef(t.oid), t.tgenabled) from r join pg_trigger t on t.tgrelid = r.oid where not t.tgisinternal
union all select format('view %s %s', relname, md5(pg_get_viewdef(oid))) from r where relkind in ('v', 'm')
union all select format('statistics %s', pg_get_statisticsobjdef(s.oid)) from pg_statistic_ext s join r on r.oid = s.stxrelid
union all select format('function %s %s', p.oid::regprocedure, md5(case p.prokind when 'a' then p.prosrc else pg_get_functiondef(p.oid) end)) from pg_proc p join pg_namespace n on n.oid = p.pronamespace where n.nspname = 'public' and not exists (select from pg_depend d where d.objid = p.oid and d.deptype = 'e')
union all select format('type %s %s %s', t.typname, t.typtype, (select string_agg(e.enumlabel, ',' order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid)) from pg_type t join pg_namespace n on n.oid = t.typnamespace where n.nspname = 'public' and t.typtype in ('e', 'd') and not exists (select from pg_depend d where d.objid = t.oid and d.deptype = 'e')
union all select format('extension %s %s', extname, extversion) from pg_extension
union all select format('migration %s', version) from public.schema_migrations
order by 1;
