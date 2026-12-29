-- Puts right a database that ran the first text of 20261225215433_search_omit_plan_bindings, which
-- took the needs and issue values of a plan's tasks out of the search index. The function that the
-- first text created is the sign of it. A database without that function is left as it is, with no
-- table locked: the LOCK statement is dynamic, because the runner takes its first lock on each table
-- that a DO body names in one, also where the body returns.
--
-- It writes the versions whose indexed text the first text changed, and the documents, issues,
-- search items and issue history made from them. A queued refresh can leave a search item behind its
-- document, so each item of such a document is compared. A narrowed history row becomes whole and
-- loses its mark, and the keyword fill narrows it again. An issue's vector and item follow the
-- plan's latest version.
--
-- The way back is an image rollback alone.
do $repair$
begin
  if to_regprocedure('public.search_without_plan_bindings(text)') is null then
    return;
  end if;

  perform pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);
  perform 1 from public.search_text_versions_fill where id = 1 for update;
  execute 'lock table public.artifact_versions in share row exclusive mode';

  create temporary table plan_value_versions on commit drop as
  select v.id, v.artifact_id, v.number, whole.markdown
    from public.artifact_versions v
   cross join lateral (
     select coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number)) as markdown offset 0
   ) whole
   where (strpos(v.markdown, ':::plan_task{') > 0 or v.markdown is null and exists (
           select from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null))
     and (public.search_without_plan_bindings(whole.markdown) is distinct from whole.markdown
          or public.search_document_text(whole.markdown) is distinct from
             public.search_text(regexp_replace(whole.markdown, '(?s):::ask\{.*?:::', '', 'g')));

  create or replace function public.search_document_text(markdown text) returns text
  language sql immutable parallel safe strict as $$
  select search_text(regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g'))
$$;
  drop function public.search_without_plan_bindings(text);

  update public.artifact_versions v
     set search = public.search_vector('', public.search_document_text(r.markdown))
    from plan_value_versions r
   where v.id = r.id;

  update public.document_search d
     set search = v.search
    from plan_value_versions r
    join public.artifact_versions v on v.id = r.id
   where d.artifact_id = r.artifact_id and d.number = r.number
     and d.search is distinct from v.search;

  update public.issues i
     set search = public.issue_search_vector(i.key, i.title, latest.markdown)
    from (
      select a.issue_key, r.markdown
        from plan_value_versions r
        join public.artifacts a on a.id = r.artifact_id and a.is_primary
       where r.number = (select max(v.number) from public.artifact_versions v where v.artifact_id = r.artifact_id)
    ) latest
   where i.key = latest.issue_key
     and i.search is distinct from public.issue_search_vector(i.key, i.title, latest.markdown);

  update public.search_items s
     set text = whole.text, search = whole.search
    from (
      select a.id::text as id,
             public.search_text(a.name) || ' ' || public.search_text(a.slug) || E'\n' ||
               public.search_document_text(coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number), '')) as text,
             coalesce(d.search, ''::tsvector) as search
        from (select distinct artifact_id from plan_value_versions) affected
        join public.artifacts a on a.id = affected.artifact_id
        join public.document_search d on d.artifact_id = a.id
        join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number
    ) whole
   where s.kind = 'document' and s.id = whole.id
     and (s.text, s.search) is distinct from (whole.text, whole.search);

  update public.search_items s
     set text = whole.text, search = whole.search
    from (
      select i.key,
             public.search_text(i.key) || ' ' || public.search_text(i.title) || E'\n' ||
               public.search_document_text(coalesce(public.issue_embedding_spec(i.key), '')) as text,
             coalesce(i.search, ''::tsvector) as search
        from (select distinct artifact_id from plan_value_versions) affected
        join public.artifacts a on a.id = affected.artifact_id and a.is_primary
        join public.issues i on i.key = a.issue_key
    ) whole
   where s.kind = 'issue' and s.id = whole.key
     and (s.text, s.search) is distinct from (whole.text, whole.search);

  with rebuilt as (
    update public.search_text_versions h
       set search = public.issue_search_vector(h.id, h.body, r.markdown)
      from plan_value_versions r
     where h.kind = 'issue' and h.spec_artifact_id = r.artifact_id and h.spec_version = r.number
    returning h.id, h.event_seq
  )
  delete from public.search_text_versions_spec mark using rebuilt
   where mark.id = rebuilt.id and mark.event_seq = rebuilt.event_seq;
end;
$repair$;
