create function public.dispatch_document_words(words text[]) returns table (artifact_id uuid, created_at timestamptz, search tsvector)
language sql stable parallel safe security definer rows 1000
set search_path = pg_catalog, public, pg_temp
as $$
  select t.artifact_id, t.created_at, found.search
    from public.document_search t
    join (select w.no, string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
                                  || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector as search
            from public.document_words w
           where w.word = any(words)
           group by w.no) found on found.no = t.words_no
   where t.words_version = t.number
     and (not (select public.dispatch_request_role()) or (((t.project_key is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or t.project_key in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or (t.project_key is null and (((select public.dispatch_viewer_open())) or (t.owner is not null and t.parties && ((select public.dispatch_viewer_parties()))::text[]))))))
$$;
