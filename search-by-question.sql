-- 8-search-by-question.sql: the function of the second pull request in its new form, to be timed.
-- Called with the words of the question and the question as the index can answer it:
--   select * from document_words_of(array(select distinct ... the words of q ...),
--          regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery)
-- and the caller then tests found.search @@ q.tsq and ranks by found.search, as today.
-- enable_seqscan = off: PostgreSQL does not know that reading document_search.search for each row is dear, so for a
-- question of common words it would read the word list of every document.
create or replace function document_words_of(words text[], wanted tsquery) returns table (artifact_id uuid, created_at timestamptz, search tsvector)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
rows 1000
as $$
  select t.artifact_id, t.created_at, found.search
    from (select h.artifact_id, h.created_at, h.words_no from public.document_search h
           where h.search @@ wanted and h.words_version = h.number
             -- the rule that shows a document to a request stands here
          offset 0) t
    cross join lateral (select string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
                                          || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector as search
                          from public.document_words w
                         where w.word = any(words) and w.no = t.words_no) found
   where found.search is not null
$$;
