-- parent-analyze.sql: gives the partitioned table meaning_vectors statistics as a whole again, and nothing to its parts.
\timing on
analyze only public.meaning_vectors;
select 'AFTER', c.reltuples::bigint, (select count(*) from pg_stats s where s.schemaname = 'public' and s.tablename = 'meaning_vectors'), 'parts with statistics', (select count(distinct s.tablename) from pg_stats s where s.schemaname = 'public' and s.tablename like 'meaning\_vectors\_%') from pg_class c where c.oid = 'public.meaning_vectors'::regclass;
