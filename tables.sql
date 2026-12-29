\set ON_ERROR_STOP 1
set max_parallel_workers_per_gather = 6;
set statement_timeout = 0;
create table if not exists corpus.touched (tab text, id text, primary key (tab, id));
-- One line for each table and part: name, part, rows, hash of its whole rows, then column=hash. "built" is what the generator wrote and nothing changed since, "after" what the tester's scripts added or changed: they began with the table corpus.thread_was. A row that corpus.touched names is "after" too: a rebuilt database names the rows that the old one's scripts changed. The planting rewrites every row of the two keyword tables, so these are read whole and without their search column.
with mark as (select xmin as x from pg_class where oid = 'corpus.thread_was'::regclass),
cols as (select c.oid, n.nspname, c.relname, a.attname, a.attnum, t.typname from pg_class c join pg_namespace n on n.oid = c.relnamespace join pg_attribute a on a.attrelid = c.oid join pg_type t on t.oid = a.atttypid
  where n.nspname in ('public', 'corpus') and c.relkind = 'r' and a.attnum > 0 and not a.attisdropped and a.attgenerated = '' and not exists (select from pg_depend d where d.objid = c.oid and d.deptype = 'e') and not (c.relname in ('search_text_versions', 'document_search') and a.attname = 'search'))
select format('select %L, part, count(*), coalesce(sum(hashtextextended(concat_ws(''|'', %s), 0)), 0), %s from (select %s as part, %s from %I.%I t offset 0) h group by part order by part desc;', nspname || '.' || relname,
    string_agg(format('c%s', attnum), ', ' order by attnum), string_agg(format('%L || coalesce(sum(c%s), 0)', attname || '=', attnum), ', ' order by attnum),
    case when relname in ('search_text_versions', 'document_search') then '''built''' else format('case when age(t.xmin) > %s%s then ''built'' else ''after'' end', (select age(x) from mark), case when relname in ('comments', 'artifacts', 'artifact_versions') then format(' and not exists (select from corpus.touched o where o.tab = %L and o.id = t.id::text)', relname) end) end,
    string_agg(format('coalesce(hashtextextended(%s, %s), 7) as c%s', case when typname in ('vector', 'halfvec') then format('encode(%s_send(t.%I), ''base64'')', typname, attname) else format('t.%I::text', attname) end, attnum, attnum), ', ' order by attnum), nspname, relname)
  from cols group by nspname, relname order by nspname, relname \gexec
