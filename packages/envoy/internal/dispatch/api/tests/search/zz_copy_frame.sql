-- FORMNAME: what the walks and the reads of rows cost for comments and documents in one large project.
-- psql "$DSN" -X -q -v project=KEY [-v vector_ids=KEY-1,KEY-2,...] -f FORMNAME.sql
-- It asks with the stored vectors of 20 issues of the project: the named ones, else 20 that it picks.
-- It writes temporary tables only. Its output holds times, node names, rows and pages, and no vector and no text.
-- Needs psql 11 or later, the migrations of January's server, and the graphs of both kinds built.
\set ON_ERROR_STOP on
\pset pager off
\if :{?vector_ids}
\else
\set vector_ids ''
\endif
set statement_timeout = 0;
set idle_in_transaction_session_timeout = 0;
set transaction_timeout = 0;
create temp table copy_vectors as
select row_number() over (order by id) as n, project_key as project, model, embedding::text as vector,
       binary_quantize(subvector(embedding, 1, 1024))::text as bits
  from (select * from meaning_vectors
         where project_key = :'project' and kind = 'issue' and embedding is not null
           and (:'vector_ids' = '' or id = any(string_to_array(:'vector_ids', ',')))
         order by md5(id) limit 20) v;
select count(*) as vectors from copy_vectors;
do $check$
declare
  p regclass := to_regclass('public.' || (select public.meaning_vectors_partition_name(project) from copy_vectors limit 1));
  graph text;
  pieces bigint;
  of_kind text;
begin
  if (select count(*) from copy_vectors) = 0 then
    raise exception 'The project has no issue with a stored vector, so there is nothing to ask with.';
  end if;
  foreach of_kind in array array['comment', 'document'] loop
    if p is null then
      raise exception 'The project has no partition of meaning_vectors.';
    end if;
    execute format('select count(*) from %s where kind = %L', p, of_kind || '_block') into pieces;
    if pieces = 0 then
      raise exception 'The project has no pieces of its % texts in meaning_vectors, so there is nothing to measure.', of_kind;
    end if;
    graph := (select x.relname from pg_index i join pg_class x on x.oid = i.indexrelid join pg_class c on c.oid = i.indrelid
               where i.indrelid = p and x.relname = c.relname || '_' || of_kind || '_hnsw' and i.indisvalid and i.indisready and i.indislive);
    if graph is null then
      raise exception 'The graph of the % texts is missing or not built to its end.', of_kind;
    end if;
    raise notice '% pieces of % texts, graph %', pieces, of_kind, graph;
  end loop;
end
$check$;
create temp table copy_statements (kind text, name text, settings text[], body text);
insert into copy_statements values
-- STATEMENTS;
create temp table copy_runs (kind text, name text, n int, part int, ms float8, planning float8, execution float8, answer int, plan jsonb);

create function pg_temp.copy_run(of_kind text, of_name text, v copy_vectors, part int, projects text[], ids text[], owners text[], distances float8[]) returns text
language plpgsql as $run$
declare
  s copy_statements;
  setting text;
  body text;
  flag boolean;
  found_rows text;
  started timestamptz;
  took float8;
  plan json;
begin
  select * into strict s from copy_statements c where c.kind = of_kind and c.name = of_name;
  foreach setting in array s.settings loop
    execute setting;
  end loop;
  body := format(s.body, v.vector, v.model, v.project, v.bits, projects, ids, owners, distances, array[v.project]);
  execute body into flag, found_rows;
  started := clock_timestamp();
  execute body into flag, found_rows;
  took := 1000 * extract(epoch from clock_timestamp() - started);
  execute 'explain (analyze, buffers, timing off, format json) ' || body into plan;
  insert into copy_runs values (of_kind, of_name, v.n, part, took, (plan->0->>'Planning Time')::float8, (plan->0->>'Execution Time')::float8, length(found_rows), plan::jsonb);
  if of_name <> 'rows' and (flag is distinct from true or coalesce(jsonb_array_length(found_rows::jsonb), 0) = 0) then
    raise exception 'The % over the % texts found no row (graph current: %), so its times say nothing.', of_name, of_kind, flag;
  end if;
  return found_rows;
end
$run$;

do $measure$
declare
  v copy_vectors;
  of_kind text;
  walked text;
  p record;
begin
  for v in select * from copy_vectors order by n loop
    foreach of_kind in array array['comment', 'document'] loop
      if exists (select 1 from copy_statements s where s.kind = of_kind and s.name = 'walk') then
        perform pg_temp.copy_run(of_kind, 'walk', v, 0, null, null, null, null);
      end if;
      walked := pg_temp.copy_run(of_kind, 'untested walk', v, 0, null, null, null, null);
      for p in
        select i / 350 as part, array_agg(project order by i) as projects, array_agg(id order by i) as ids, array_agg(owner order by i) as owners,
               array_agg(null::float8) as distances
          from (select r->>'meaning_project' as project, r->>'meaning_id' as id, r->>'meaning_owner' as owner,
                       row_number() over (order by (r->>'meaning_distance')::float8, r->>'meaning_id') - 1 as i
                  from jsonb_array_elements(walked::jsonb) r) x
         where i < CUTROWS
         group by i / 350 order by 1
      loop
        perform pg_temp.copy_run(of_kind, 'rows', v, p.part::int, p.projects, p.ids, p.owners, p.distances);
      end loop;
    end loop;
  end loop;
end
$measure$;

\echo
\echo 'FORMNAME: each statement, ms (run once before, then timed; planning and execution are from a further run under EXPLAIN)'
select kind, name, count(*) as runs, round(avg(ms)::numeric, 1) as mean, round((percentile_cont(0.5) within group (order by ms))::numeric, 1) as median,
       round((percentile_cont(0.95) within group (order by ms))::numeric, 1) as p95, round(avg(planning)::numeric, 1) as planning, round(avg(execution)::numeric, 1) as execution
  from copy_runs group by kind, name order by kind, name desc;
\echo 'FORMNAME: each search, ms: all parts of the rows of one search together'
select kind, name, count(*) as searches, round(avg(parts), 1) as parts, round(avg(ms)::numeric, 1) as mean, round((percentile_cont(0.5) within group (order by ms))::numeric, 1) as median,
       round((percentile_cont(0.95) within group (order by ms))::numeric, 1) as p95
  from (select kind, name, n, count(*) as parts, sum(ms) as ms from copy_runs group by kind, name, n) s group by kind, name order by kind, name desc;
\echo 'FORMNAME: the nodes of each plan, means of one run'
with recursive nodes as (
  select kind, name, n, part, plan->0->'Plan' as node, array[1::bigint] as path from copy_runs
  union all
  select o.kind, o.name, o.n, o.part, c.node, o.path || c.place
    from nodes o cross join lateral jsonb_array_elements(o.node->'Plans') with ordinality c(node, place)
)
select kind, name, repeat('  ', cardinality(path) - 1) || (node->>'Node Type') as node,
       coalesce(node->>'Index Name', node->>'Relation Name', node->>'CTE Name', node->>'Subplan Name', '') as reads,
       count(*) as runs, round(avg((node->>'Actual Rows')::numeric * (node->>'Actual Loops')::numeric), 1) as rows,
       round(avg((node->>'Actual Loops')::numeric), 1) as loops,
       round(avg((node->>'Shared Hit Blocks')::numeric), 1) as pages_in_memory, round(avg((node->>'Shared Read Blocks')::numeric), 1) as pages_read
  from nodes group by kind, name, path, 3, 4 order by kind, name desc, path;
