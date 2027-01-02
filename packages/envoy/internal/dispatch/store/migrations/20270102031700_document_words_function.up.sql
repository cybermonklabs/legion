-- dispatch_document_words answers a search at a past time with the words of the documents that match it now.
--
-- document_search.search holds the whole word list of a document in one value, and a search for words that thousands of
-- documents hold reads that value of each of them. This function takes the documents from the word index of
-- document_search and the places of the question's own words from document_words, which has a row for each word.
--
-- A question can name a phrase that each of its answers must hold. Then the function first reads the rows of the
-- phrase's words alone, and the rows of the other words only for the documents that hold the phrase.
--
-- A document whose rows are not those of its newest version is answered with its own word list, so an answer never waits
-- for the step that stores the rows. The caller tests the whole question on each document that it gets.
--
-- It runs as its owner, because document_words is closed to requests: a row does not say whose document it belongs to. It
-- shows a request only the documents that the policies of document_search show to it. enable_seqscan is off, because the
-- planner cannot tell how few rows of document_words a question needs.
set local lock_timeout = '500ms';

create function public.dispatch_document_words(words text[], wanted tsquery, phrase_words text[], phrase tsquery, project text, saved_until timestamptz) returns table (artifact_id uuid, created_at timestamptz, search tsvector)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
rows 1000
as $$
  with hits as materialized (
    select t.artifact_id, t.created_at, case when t.words_version = t.number then t.words_no end as no,
           case when t.words_version is distinct from t.number then t.search end as search
      from public.document_search t
     where t.search @@ wanted and t.created_at <= saved_until
       and (project = '' or t.project_key = project or (t.project_key is null and t.owner is null))
       and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[]))))))
  ), held as materialized (
    select w.no
      from public.document_words w
     where w.word = any(phrase_words) and w.no = any(array(select hits.no from hits where hits.no is not null))
     group by w.no
    having string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
                                || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector @@ phrase
  )
  select h.artifact_id, h.created_at, coalesce(h.search, found.search)
    from hits h
    left join (select w.no, string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
                                || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector as search
                 from public.document_words w
                where w.word = any(words)
                  and w.no = any(case when phrase is null then array(select hits.no from hits where hits.no is not null)
                                      else array(select held.no from held) end)
                group by w.no) found on found.no = h.no
$$;
revoke all on function public.dispatch_document_words(text[], tsquery, text[], tsquery, text, timestamptz) from public;
grant execute on function public.dispatch_document_words(text[], tsquery, text[], tsquery, text, timestamptz) to dispatch_app;
