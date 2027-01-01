-- 20261229081258_search_texts_nearest.up.sql
--
-- search_texts_nearest answers the embedded texts of one kind that were embedded by a time, of one
-- project or, where p_project is null, of all, the nearest to p_query first. A search by meaning at
-- a past time reads them in this order and tests each until it has enough.
--
-- It compares every text. It orders by the distance plus 0, which no vector index can serve,
-- because the walk of such an index is approximate and can miss a text. A text whose distance is
-- not a number, as that of a zero vector, is left out, as a vector index leaves it out. Texts at
-- one distance come in the order of their ids: from parallel workers they would come in another
-- order each time, and a search that stops among them would keep other texts each time.
--
-- The comparison is a function so that PostgreSQL plans it by itself, with parallel workers. A
-- vector lies out of its row, so reading it is most of the work, and the planner's estimate leaves
-- that out: without the settings below it asks for no worker. In the search's own statement it
-- never does, since that statement calls functions that no worker may run.
-- The order stands beside `offset 0`: PostgreSQL gives no worker to a query inside another that has
-- an offset, unless that query's own plan already gathers them.
create function public.search_texts_nearest(p_kind text, p_model text, p_by timestamptz, p_project text, p_query vector)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 30000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set work_mem = '32MB'
as $$
begin
  for i in 1..4 loop
    perform count(x.embedding <=> p_query) from public.embeddings x where x.kind = p_kind;
  end loop;
  return query
    select compared.id, compared.covers, compared.distance
      from (select x.id, x.covers, x.embedding <=> p_query as distance
              from public.embeddings x
             where x.kind = p_kind and x.embedding is not null and x.model = p_model and x.embedded_at <= p_by
             order by x.embedding <=> p_query, x.id
            offset 0) compared
     where compared.distance < 'NaN';
end
$$;
