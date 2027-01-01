\pset tuples_only on
\pset format unaligned
\pset fieldsep ' | '
select 'EXTENSION', name, default_version from pg_available_extensions where name in ('pg_prewarm', 'pg_buffercache') order by 2;
with t as (select oid, reltoastrelid as o from pg_class where oid = 'public.search_text_versions'::regclass),
parts as (select oid, 'rows' as part from t union all select o, 'outside' from t where o <> 0 union all select indexrelid, case when indrelid = t.oid then 'indexes' else 'index of outside' end from pg_index, t where indrelid in (t.oid, t.o))
select 'BLOCKS', part, sum(pg_relation_size(oid) / 8192)::bigint, (sum(sum(pg_relation_size(oid) / 8192)) over ())::bigint as whole, (196608 + sum(sum(pg_relation_size(oid) / 8192)) over ())::bigint as with_1536_mb from parts group by part order by part;
