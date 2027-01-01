-- The function of migration 20261230000616, in a schema of its own, for the timing run alone. public stays as it is.
create schema timesearch;
create function timesearch.search_author_words(searched_author text, searched_kind text, words tsquery)
returns table (item tid)
language plpgsql stable
set enable_seqscan = off
set enable_bitmapscan = on
set enable_indexscan = off
set work_mem = '16MB'
set plan_cache_mode = force_custom_plan
set search_path = pg_catalog
as $$
begin
  return query select s.ctid from public.search_items s
    where s.kind = searched_kind and s.author->>'id' = searched_author and s.search @@ words;
end $$;
grant usage on schema timesearch to public;
