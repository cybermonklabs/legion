-- 20270102055114_search_texts_copied_reads_copies_alone.up.sql
--
-- search_texts_copied answers the p_first nearest embedded texts of one kind by a time, of one project or, where
-- p_project is null, of all. It compares them by the half-precision vectors in the rows of meaning_vectors alone and
-- reads no vector of embeddings.
--
-- embeddings says which texts there are, when each was embedded and what it covers. A text has the distance of the copy
-- that stands under its own project label and has the model searched. A text without such a copy is left out, and so is
-- one whose distance is not a number, as that of a zero vector.
--
-- A copy counts only where the caller's snapshot shows its partition as attached. PostgreSQL plans by the partitions of
-- now and reads rows by the snapshot, so it would read the old rows of a partition that was attached since.
--
-- item_vector is null for a vector of an unusual length, so the vector outside the row stands in for it.
--
-- The coalesce around the distance makes PostgreSQL work it out where it reads the copy. Without it the join carries
-- the vectors, and a hash of the copies holds all of them in shared memory: 169 MB for 54,000 parts of asks.
--
-- It walks no index row by row: the rows of one kind lie scattered, and a bitmap of their pages lets PostgreSQL read
-- those ahead, in long stretches. It is a function so that PostgreSQL plans it by itself, with parallel workers.
--
-- It runs with its caller's rights. Servers of the release before call it with the same arguments and go on.
create or replace function public.search_texts_copied(p_kind text, p_model text, p_by timestamptz, p_project text, p_query vector, p_first bigint)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 4000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set enable_indexscan = off
  set work_mem = '32MB'
as $$
declare
  v_query constant public.halfvec(1536) := p_query::public.halfvec(1536);
  v_partitions constant oid[] := array(select h.inhrelid from pg_catalog.pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass);
begin
  return query
    select compared.id, compared.covers, compared.distance
      from (select x.id, x.covers, coalesce(v.distance, 'NaN') as distance
              from public.embeddings x
              left join (select c.project_key, c.id, coalesce(coalesce(c.item_vector, c.embedding) <=> v_query, 'NaN') as distance
                           from public.meaning_vectors c
                          where c.kind = p_kind and c.model = p_model and (p_project is null or c.project_key = p_project)
                            and c.tableoid = any (v_partitions)) v
                on v.id = x.id and v.project_key = x.project_key
             where x.kind = p_kind and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by 3, x.id
             limit p_first) compared
     where compared.distance < 'NaN';
end
$$;

-- Only the function above, as it was, called it. Servers of the release before call only search_texts_copied, which keeps
-- its arguments, and never this function themselves.
-- squawk-ignore ban-drop-function
drop function public.dispatch_meaning_owners_queued(text);
