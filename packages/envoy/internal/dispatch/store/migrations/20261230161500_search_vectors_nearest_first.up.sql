-- 20261230161500_search_vectors_nearest_first.up.sql
--
-- search_vectors_nearest_first answers what search_vectors_nearest does, and no more than its first
-- p_first texts, or all of them where p_first is null.
create function public.search_vectors_nearest_first(p_kind text, p_model text, p_by timestamptz, p_project text, p_query public.vector, p_first integer)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 4000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set work_mem = '32MB'
as $$
begin
  return query
    select compared.id, compared.covers, compared.distance
      from (select x.id, x.covers, x.embedding <=> p_query as distance
              from public.search_vectors x
             where x.kind = p_kind and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by x.embedding <=> p_query, x.id
             limit p_first) compared
     where compared.distance < 'NaN';
end
$$;
