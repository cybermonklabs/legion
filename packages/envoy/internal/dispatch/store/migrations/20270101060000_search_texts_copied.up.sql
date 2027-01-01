-- 20270101060000_search_texts_copied.up.sql
--
-- search_texts_copied answers the p_first nearest embedded texts of one kind by a time, as
-- search_texts_nearest does, but compares most of them by the half-precision vector in the rows of
-- meaning_vectors. A distance can differ from the exact one by the rounding of that vector, so the reader
-- compares the texts near its border again by their vectors in embeddings.
--
-- embeddings says which texts there are, when each was embedded and what it covers. A text takes the vector
-- of its copy only where the copy stands under the text's own project label, has the model searched, and its
-- owner waits for no repair. Every other text is compared by its vector in embeddings. So a missing copy, a
-- copy left in an old project, a second copy and a copy of an old text change no answer.
--
-- The coalesce makes PostgreSQL work out a distance where it reads the copy. Without it the join carries the
-- vectors, and a hash of the copies holds all of them in shared memory: 169 MB for 54,000 parts of asks.
--
-- It walks no index row by row: the rows of one kind lie scattered, and a bitmap of their pages lets PostgreSQL
-- read those ahead, in long stretches.
--
-- It is a function for the reason that search_texts_nearest is one: PostgreSQL then plans it by itself, with
-- parallel workers.
create function public.search_texts_copied(p_kind text, p_model text, p_by timestamptz, p_project text, p_query vector, p_first bigint)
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
  v_queued constant text[] := array(select distinct r.owner_id from public.meaning_vectors_owner_repairs r where r.kind = p_kind);
begin
  return query
    select compared.id, compared.covers, compared.distance
      from (select x.id, x.covers,
                   case when v.distance < 'NaN' then v.distance else (x.embedding <=> p_query) + 0 end as distance
              from public.embeddings x
              left join (select c.project_key, c.id, coalesce(c.item_vector <=> v_query, 'NaN') as distance
                           from public.meaning_vectors c
                          where c.kind = p_kind and c.model = p_model and (p_project is null or c.project_key = p_project)
                            and split_part(c.id, '#', 1) <> all (v_queued)) v
                on v.id = x.id and v.project_key = x.project_key
             where x.kind = p_kind and x.embedding is not null and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by 3, x.id
             limit p_first) compared;
end
$$;
