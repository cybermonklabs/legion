-- 9-search-by-question-two-lists.sql: the function as the second pull request builds it.
-- The caller, in the statement of the search at a cut, for a question q with querytree(q.tsq) <> 'T':
--   from public.dispatch_document_words_trial(
--          array(select distinct replace(replace(found[1], '''''', ''''), '\\', '\')
--                  from regexp_matches(q.tsq::text, '''((?:[^'']|'''')*)''', 'g') found),     every word, the excluded ones too
--          regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery,                 the wanted words alone
--          '<project key, or empty for all>', <the time asked for>) v
--   join artifacts a ... where v.search @@ q.tsq, ranked by ts_rank_cd over v.search, as today
-- For a question with querytree(q.tsq) = 'T' the search goes today's way.
-- The trial has no rule for the reader: the real function adds (not dispatch_request_role() or <the policy>) to hits.
-- work_mem: with 4 MB the sort of the rows goes to disk. 16 MB is a guess that the timing has to confirm: try 4, 8 and
-- 16 MB with  alter function ... set work_mem = '...'.
create or replace function public.dispatch_document_words_trial(words text[], wanted tsquery, project text, saved_until timestamptz)
returns table (artifact_id uuid, created_at timestamptz, search tsvector)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
set work_mem = '16MB'
rows 1000
as $$
  with hits as materialized (
    select t.artifact_id, t.created_at, case when t.words_version = t.number then t.words_no end as no,
           case when t.words_version is distinct from t.number then t.search end as search
      from public.document_search t
     where t.search @@ wanted
       and (project = '' or t.project_key = project or t.project_key is null)
       and t.created_at <= saved_until
  )
  select h.artifact_id, h.created_at, coalesce(h.search, found.search)
    from hits h
    left join (select w.no, string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
                                       || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector as search
                 from public.document_words w
                where w.word = any(words) and w.no = any(array(select hits.no from hits where hits.no is not null))
                group by w.no) found on found.no = h.no
$$;
