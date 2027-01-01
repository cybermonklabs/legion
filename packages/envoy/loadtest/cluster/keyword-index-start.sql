-- keyword-index-start.sql: do the new keyword indexes of search_items hold their rows in the order of the table, and do they return every row?
--
-- WHEN. Directly after pg_repack or another build has ended, before the first join of the new segments. After the first join the check
-- of search results (dropped-word-check-sql) is the right one for the order; part 1 then prints "undecided, segments joined since the build".
-- Part 2 (the rows that each index returns) is right at any time.
-- RUN. psql "<connection>" -X -f keyword-index-start.sql    Read only, one connection, two statements for each index, counts only.
-- RIGHTS. SELECT on search_items (kind, name, text, ctid). Without ctid each line is an error, never "no sign".
-- TIME. On a copy of production's size (246,883 blocks): 10 s for all, the longest statement 2.5 s, 31 December, measured with
-- the version before the last change to the counting.
-- An index starts no new list after 10 s, and a statement is cut off at 30 s. A line "canceling statement due to statement timeout"
-- is no result for that index: run the file again.
--
-- WHY. pg_textsearch 1.5.1 needs the rows of a build in the order of their addresses. A build that starts in the middle of the
-- table breaks that. Searches stay right until the first join, and lose rows after it.
-- LIMIT. Part 1 does not see what rows updated in place before a build do. After a parallel build, part 2 sees it. After a build by one
-- process they can lose words at a later join, and neither part sees that. pg_repack cannot leave such rows: it
-- writes a new table by inserts only. In four test runs, a count over the index files found 0 rows out of order after it
-- (made-up tables, the largest index 120,000 rows, builds one after the other, no --jobs).
--
-- LINE 1. "A build can start in the middle: no": no build on this server starts in the middle of this table. After pg_repack, both
-- causes are then excluded, and the verdicts below only confirm it.
-- VERDICTS. "no sign": good. At least 300 rows were compared. A start in the first 0.5% of the table (my estimate) or in its last
--   2% could still be missed, so read this verdict together with line 1.
--   "OUT OF ORDER": the index was built in another order, and rows will be lost at its first join. Run pg_repack again, with
--   -c synchronize_seqscans=off in PGOPTIONS. A join in between does not hinder that repair.
--   "unclear" (only where line 1 says YES): rows written since the build, or a start near the end of the table. Repair nothing on
--   this verdict alone: run dropped-word-check-sql after the first join.
--   "undecided, too few rows": not enough rows with equal scores to judge. Rely on line 1, and run dropped-word-check-sql after
--   the first join.
-- COLUMNS. index, its segments, lists used, lists not used, rows kept, of them out of order, rows kept from the last 2% of the
-- table, verdict, share out of order, time.
-- HOW. Of the rows with one score, a list keeps those that stand first in the index. So a list that ends inside such a group must
-- keep the rows at the lowest addresses. A build from the middle keeps a solid block of others; new rows stand alone.
\set QUIET on
\set VERBOSITY terse
\set SHOW_CONTEXT never
\pset tuples_only on
\pset format unaligned
set default_transaction_read_only = on; set statement_timeout = '30s'; set lock_timeout = '1s'; set client_min_messages = notice;
set jit = off; set enable_seqscan = off; set enable_bitmapscan = off; set enable_sort = off; set max_parallel_workers_per_gather = 0; set application_name = 'keyword-index-start';
select 'search_items: ' || t.blocks || ' blocks. A quarter of shared_buffers: ' || s.quarter || ' blocks. A build can start in the middle: ' || case when t.blocks > s.quarter then 'YES' else 'no' end
  from (select pg_relation_size('public.search_items') / current_setting('block_size')::int as blocks) t, (select setting::bigint / 4 as quarter from pg_settings where name = 'shared_buffers') s;
select format($make$do $do$
declare
  word text; cut record; c refcursor; tid tid; score float8; tids tid[]; scores float8[]; first tid[]; whole boolean; k int; got record; began timestamptz := clock_timestamp();
  cuts int := 0; unused int := 0; kept bigint := 0; early bigint := 0; ending bigint := 0; blocks bigint := pg_relation_size('public.search_items') / current_setting('block_size')::int;
  large boolean := blocks > (select setting::bigint / 4 from pg_settings where name = 'shared_buffers');
  levels int[] := bm25_level_counts(to_regclass('public.' || %1$L)); segments int := (select sum(l) from unnest(levels) l);
  list text := $q$select ctid, bm25_get_current_score() from search_items where %2$s order by %3$s <@> to_bm25query(%%1$L, %1$L) limit %%2$s$q$;
begin
  foreach word in array array['test', 'run', 'file', 'check', 'review', 'fix', 'add', 'error', 'change', 'issue', 'build', 'work'] loop
    tids := '{}'; scores := '{}'; whole := false;
    perform bm25_debug_scoring_passes(true); open c for execute format(list, word, 3000);
    loop
      fetch c into tid, score; whole := not found; exit when whole or bm25_debug_scoring_passes() > 1; tids := tids || tid; scores := scores || score;
    end loop;
    close c;
    for cut in select g.score, g.n, g.upto from (select l.score, count(*)::int as n, max(l.pos)::int as upto from unnest(scores) with ordinality l(score, pos) group by l.score) g
                where g.n >= 6 and (g.upto < cardinality(scores) or (whole and g.upto < 3000)) order by g.n desc limit 4 loop
      k := cut.upto - cut.n + cut.n / 2;
      for attempt in 1 .. 3 loop
        exit when clock_timestamp() - began > interval '10 seconds';
        first := '{}'; perform bm25_debug_scoring_passes(true); open c for execute format(list, word, k);
        loop
          fetch c into tid, score; exit when not found or bm25_debug_scoring_passes() > 1; if score = cut.score then first := first || tid; end if;
        end loop;
        close c;
        exit when cardinality(first) between cut.n / 4 + 1 and cut.n - cut.n / 4 - 1;
        k := k + cut.n / 2 - cardinality(first);
      end loop;
      if cardinality(first) = 0 or cardinality(first) >= cut.n then unused := unused + 1; continue; end if;
      select count(*) filter (where g.kept) as kept, count(*) filter (where g.kept and g.next and g.tid > g.lowest and (g.tid::text::point)[0] < blocks * 0.98) as early,
          count(*) filter (where g.kept and g.tid > g.lowest and (g.tid::text::point)[0] >= blocks * 0.98) as ending into got
        from (select l.tid, l.kept, lead(l.kept) over (order by l.tid) as next, min(l.tid) filter (where not l.kept) over () as lowest
                from (select u.tid, u.tid = any(first) as kept from unnest(tids, scores) u(tid, score) where u.score = cut.score) l) g;
      cuts := cuts + 1; kept := kept + got.kept; early := early + got.early; ending := ending + got.ending;
    end loop;
  end loop;
  raise notice '%%', rpad(%1$L, 32) || lpad(segments::text, 5) || lpad(cuts::text, 5) || lpad(unused::text, 8) || lpad(kept::text, 7) || lpad(early::text, 7) || lpad(ending::text, 7) || '  ' ||
    case when segments <> 1 and levels[1] <> segments then 'undecided, segments joined since the build' when early * 20 >= kept and kept > 0 then 'OUT OF ORDER' when kept < 300 then 'undecided, too few rows' when early + ending > 0 and large then 'unclear' else 'no sign' end || ', ' || round(100.0 * early / greatest(kept, 1), 1) || '%% out of order, ' || round(extract(epoch from clock_timestamp() - began) * 1000) || ' ms';
end $do$$make$, i.name, i.test, i.key)
  from (values (1, 'search_items_bm25', 'true', '(text || '''')'), (2, 'search_items_bm25_issue', 'kind = ''issue''', 'text'), (3, 'search_items_bm25_document', 'kind = ''document''', 'text'),
    (4, 'search_items_bm25_comment', 'kind = ''comment''', 'text'), (5, 'search_items_bm25_ask', 'kind = ''ask''', 'text'), (6, 'search_items_bm25_message', 'kind = ''message''', 'text'),
    (7, 'search_items_name_bm25', 'name <> ''''', '(name || '''')'), (8, 'search_items_name_bm25_issue', 'kind = ''issue'' and name <> ''''', 'name'), (9, 'search_items_name_bm25_document', 'kind = ''document'' and name <> ''''', 'name')) i(n, name, test, key) order by i.n
\gexec

-- PART 2. Does each keyword index return every row of the table that belongs in it? This is row-reach.sql, which also runs alone.
--
-- WHEN. At any time, on an index that exists: after a build, after a join of segments, on a table in use.
-- WHY.  A parallel build of pg_textsearch before 1.6.0 stores a wrong address for each row that was updated in place before the build.
--       No search by any word returns such a row, so a check that starts from search results cannot see it, and the number of rows
--       that the build reports is right. Updates after the build do no harm, and this check does not report them.
--       A parallel build in a "repeatable read" transaction also leaves out the rows committed after that transaction began, in
--       1.5.1, 1.6.0 and 1.6.1. This check sees that too.
-- HOW.  It asks the index for all rows without the word "zzqxzznone", and compares them with the rows of the table: their number,
--       and a sum over their addresses. A row that holds that word counts as lost.
--       The high cpu_operator_cost makes PostgreSQL take the keyword index and no other one.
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
