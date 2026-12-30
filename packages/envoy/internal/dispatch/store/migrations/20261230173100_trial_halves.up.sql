create view public.search_halves as
select e.kind, e.id, e.model, e.embedded_at, e.project_key, e.covers, public.l2_normalize(e.embedding)::public.halfvec(1536) as embedding
  from public.embeddings e
 where e.kind in ('issue', 'ask_part', 'message_block')
   and e.embedding is not null and e.model is not null and e.embedded_at is not null;

create function public.search_halves_nearest_first(p_kind text, p_model text, p_by timestamptz, p_project text, p_query public.vector, p_first integer)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 4000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set work_mem = '32MB'
as $$
declare
  v_query constant public.halfvec(1536) := public.l2_normalize(p_query)::public.halfvec(1536);
begin
  return query
    select compared.id, compared.covers, 1 + compared.apart
      from (select x.id, x.covers, x.embedding <#> v_query as apart
              from public.search_halves x
             where x.kind = p_kind and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by x.embedding <#> v_query, x.id
             limit p_first) compared;
end
$$;

create function public.search_halves_ready() returns boolean language sql stable as $$ select true $$;
