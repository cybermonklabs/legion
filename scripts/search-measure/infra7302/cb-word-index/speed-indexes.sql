-- Prints each index of embeddings and meaning_vectors that main's search or the head's with its
-- vector arms off reads, with whether it is there and valid, and fails where one is not, which
-- makes the reading void: without its graph a side sorts every vector of a kind, and the other
-- would win for that alone.
--
-- They are the ones that both searches name: the issue, ask and message arms walk their kind's graph
-- or read their kind in one project (embeddings_kind_project), and the own window legs read a
-- keyword candidate's windows (embeddings_window_owner). Beside them stand any others that the
-- arms' runs scanned (the speed-scans-*.json files of DISPATCH_PRESENT_OUT), once there are runs.
-- The indexes of meaning_vectors' partitions stand under one name for all of them.
\set ON_ERROR_STOP on
\set scans `cat "$DISPATCH_PRESENT_OUT"/speed-scans-*.json 2>/dev/null | paste -sd,`
create temp table read_index as
  with named(name, place) as (
    select * from unnest(array['embeddings_cosine_issue', 'embeddings_cosine_ask_part', 'embeddings_cosine_message_block',
                               'embeddings_kind_project', 'embeddings_window_owner', 'embeddings_pkey']) with ordinality
  ), scanned as (
    select s.name, sum(s.scans::bigint) filter (where run ->> 'build' = 'main') as by_main,
           sum(s.scans::bigint) filter (where run ->> 'build' = 'head-arms-off') as by_head
      from jsonb_array_elements(('[' || :'scans' || ']')::jsonb) run, jsonb_each_text(run -> 'scans') s(name, scans)
     where run ->> 'build' in ('main', 'head-arms-off') group by 1
  ), built as (
    select regexp_replace(x.relname, '^meaning_vectors_(p_[a-z0-9]+|default)', 'meaning_vectors_*') as name,
           bool_and(i.indisvalid and i.indisready and i.indislive) as valid, sum(pg_relation_size(x.oid)) as bytes
      from pg_index i join pg_class x on x.oid = i.indexrelid
     where i.indrelid = 'public.embeddings'::regclass
        or i.indrelid in (select inhrelid from pg_inherits where inhparent = to_regclass('public.meaning_vectors'))
     group by 1
  )
  select name, built.name is not null as exists, coalesce(built.valid, false) as valid, pg_size_pretty(bytes) as size,
         by_main as "scans by main", by_head as "scans by the head, arms off"
    from named full join scanned using (name) left join built using (name)
   order by place, name;
table read_index;
do $$ begin
  if exists (select from read_index where not valid) then
    raise exception 'the reading is void: a search reads an index that is missing or not valid: %',
      (select string_agg(name, ', ') from read_index where not valid);
  end if;
end $$;
