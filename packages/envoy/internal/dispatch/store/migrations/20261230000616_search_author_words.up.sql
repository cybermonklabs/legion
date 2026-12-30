-- search_author_words answers the ctids of the rows of search_items of one kind and one author that
-- hold any of `words`. It is a function for its settings: the BM25 read that calls it
-- (core.searchBM25AuthorFirst) turns bitmap scans off, and only a bitmap scan meets the author's index
-- (store.SearchAuthorIndex) with the words' GIN index. It turns plain index scans off, because for a
-- word that most items hold the planner takes one through the author's index, which reads all of the
-- author's items also where the author hardly uses the word. It has no limit of its own, because the
-- read calls it only for a search whose capped count has already visited every one of these rows.
create function public.search_author_words(searched_author text, searched_kind text, words tsquery)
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
