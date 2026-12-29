\set ON_ERROR_STOP 1
set max_parallel_workers_per_gather = 6;
set statement_timeout = 0;
select format('select %L, count(*), coalesce(sum(%s), 0) from %I.%I t;', n.nspname || '.' || c.relname,
    (select string_agg(case when t.typname in ('vector', 'halfvec') then format('coalesce(hashtextextended(encode(%s(t.%I), ''base64''), %s), 7)', t.typname || '_send', a.attname, a.attnum) else format('coalesce(hashtextextended(t.%I::text, %s), 7)', a.attname, a.attnum) end || '::numeric', ' + ' order by a.attnum)
       from pg_attribute a join pg_type t on t.oid = a.atttypid where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = ''), n.nspname, c.relname)
  from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname in ('public', 'corpus') and c.relkind = 'r' and not exists (select from pg_depend d where d.objid = c.oid and d.deptype = 'e') order by 1 \gexec
