-- row-reach.sql: does each keyword index (pg_textsearch, "bm25") return every row of its table that belongs in it?
--
-- RUN.  psql "<connection>" -X -v schema=public -v indexes=search_items_bm25,search_items_bm25_document -f row-reach.sql
--       schema: "public" if left out. indexes: names with commas and no spaces; all bm25 indexes of the schema if left out.
-- WHEN. At any time, on an index that exists: after a build, after a join of segments, on a table in use.
-- COST. Read only, one connection, one snapshot, counts only. It needs SELECT on the table, and no superuser.
--
-- WHY.  A parallel build of pg_textsearch before 1.6.0 stores a wrong address for each row that was updated in place before the build.
--       No search by any word returns such a row, so a check that starts from search results cannot see it, and the number of rows
--       that the build reports is right. Updates after the build do no harm, and this check does not report them.
--       A parallel build in a "repeatable read" transaction also leaves out the rows committed after that transaction began, in
--       1.5.1, 1.6.0 and 1.6.1. This check sees that too.
-- HOW.  It asks the index for all rows without the word "zzqxzznone", and compares them with the rows of the table: their number,
--       and a sum over their addresses. A row that holds that word counts as lost.
--       The high cpu_operator_cost makes PostgreSQL take the keyword index and no other one.
--
-- COLUMNS. Index, rows of the table that belong in it, rows that the index returned, entries read from it, lost rows, verdict, time.
-- VERDICTS.
--   "right"                       The index returns each row once. Keep it.
--   "LOST ROWS"                   Run "vacuum full <table>": it writes the table anew and builds all its indexes again, and it locks the
--                                 table for that time. Then run this file again. An index built again by one process
--                                 (max_parallel_maintenance_workers = 0) returns every row too, but it can lose words at a later join.
--   "WRONG ROWS"                  The index returns a row twice, or another row than the table has. Not seen in any test. Report it.
--   "not read through the index"  No result. Run "analyze <table>", then this file again.
--   "no such keyword index"       No result. The name or the schema is wrong, or the index is not valid.
--   A line with ERROR             No result for that index.
\set QUIET on
\set VERBOSITY terse
\set SHOW_CONTEXT never
\pset tuples_only on
\pset format unaligned
\if :{?schema}
\else
  \set schema public
\endif
\if :{?indexes}
\else
  \set indexes ''
\endif
set default_transaction_read_only = on; set default_transaction_isolation = 'repeatable read'; set statement_timeout = '30min'; set lock_timeout = '1s'; set client_min_messages = notice; set application_name = 'row-reach';
set enable_bitmapscan = off; set jit = off; set max_parallel_workers_per_gather = 0; set random_page_cost = 1; set cpu_operator_cost = 1000;
select 'rows returned: index, rows in the table, returned, entries read, lost, verdict';
with wanted as (select distinct trim(name) as name from unnest(string_to_array(:'indexes', ',')) name where trim(name) <> ''),
found as (
  select i.relname as name, i.oid, x.indrelid::regclass::text as tab, coalesce(pg_get_expr(x.indpred, x.indrelid), 'true') as test, pg_get_indexdef(i.oid, 1, false) as key,
    coalesce((select option_value from pg_options_to_table(i.reloptions) where option_name = 'text_config'), 'pg_catalog.english') as config
    from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
   where a.amname = 'bm25' and x.indisvalid and i.relnamespace = to_regnamespace(:'schema') and (not exists (select from wanted) or i.relname in (select name from wanted)))
select "do" from (
select name, format($make$do $do$
declare
  began timestamptz := clock_timestamp(); rows bigint; sum_rows numeric; got bigint; sum_got numeric; entries bigint;
  sums text := 'select count(*), coalesce(sum(hashtidextended(ctid, 0)::numeric), 0) from ' || %3$L || ' where (' || %4$L || ')';
begin
  perform set_config('default_text_search_config', %6$L, true), set_config('enable_seqscan', 'on', true); execute sums into rows, sum_rows;
  entries := pg_stat_get_xact_tuples_returned(%2$s); perform set_config('enable_seqscan', 'off', true);
  execute sums || ' and (' || %5$L || ') @@ ''!zzqxzznone''::tsquery' into got, sum_got;
  entries := pg_stat_get_xact_tuples_returned(%2$s) - entries;
  if got <> rows then execute sums || ' and (' || %5$L || ') is not null' into rows, sum_rows; end if;
  raise notice '%%', rpad(%1$L, 32) || lpad(rows::text, 10) || lpad(got::text, 10) || lpad(entries::text, 10) || lpad((rows - got)::text, 9) || '  ' ||
    case when entries = 0 and rows > 0 then 'not read through the index' when got = rows and sum_got = sum_rows then 'right' when got < rows then 'LOST ROWS' else 'WRONG ROWS' end || ', ' || round(extract(epoch from clock_timestamp() - began) * 1000) || ' ms';
end $do$$make$, name, oid, tab, test, key, config) as "do"
  from found
union all
select name, format('do $do$ begin raise notice ''%%'', %L; end $do$', rpad(name, 32) || '  no such keyword index') from wanted where name not in (select f.name from found f)
union all
select '', format('do $do$ begin raise notice ''%%'', %L; end $do$', 'no such keyword index in schema ' || :'schema') where not exists (select from wanted) and not exists (select from found)
) lines order by name
\gexec
