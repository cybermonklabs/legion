-- replaces: 20261225215433_search_omit_plan_bindings.up.sql sha256:9f883bad60915d86bc281102fd6ba5761eb5a482e88de0c8c3d4419665472d80
-- The way back is an image rollback alone. Search keeps omitting plan binding values.
-- The stored Markdown and document histories are unchanged.

set local lock_timeout = '500ms';

-- Serialize the search item and historical writers with the rebuild. Block new
-- version writes until their trigger can use the new normalizer.
select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);
select 1 from public.search_text_versions_fill where id = 1 for update;
lock table public.artifact_versions in share row exclusive mode;

-- The renderer uses HTML entities for quotes inside a quoted attribute value.
-- Copy each other quoted value whole so its text cannot look like an attribute.
create function public.search_without_plan_bindings(markdown text) returns text
language sql immutable parallel safe strict as $function$
  select case when strpos(markdown, ':::plan_task{') = 0 then markdown else (
    select string_agg(case
      when line ~ $opener$^[[:blank:]>]*(?:(?:[-+*]|[0-9]{1,9}[.)])[[:blank:]>]+)*:{3,}plan_task[{].*[}][[:blank:]\r]*$$opener$
      then regexp_replace(line, $attribute$([[:blank:]{])(?:needs|issue)[[:blank:]]*=[[:blank:]]*"[^"]*"|("[^"]*")$attribute$, '\1\2', 'g')
      else line end, chr(10) order by position)
    from string_to_table(markdown, chr(10)) with ordinality as lines(line, position)
  ) end
$function$;

create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(public.search_without_plan_bindings(regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g')))
$$;

-- Rebuild from whole Markdown when the version-form reader has not shipped.
-- Only the newer schema can contain compact versions that need reconstruction.
do $version_source$
begin
  if to_regprocedure('public.artifact_version_text(uuid,integer)') is null then
    create temporary view plan_binding_version_text as
      select id, artifact_id, number, markdown, markdown as stored_markdown, false as has_compact_text
        from public.artifact_versions;
  else
    create temporary view plan_binding_version_text as
      select v.id, v.artifact_id, v.number,
             coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number)) as markdown,
             v.markdown as stored_markdown,
             v.markdown is null and exists (
               select from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null
             ) as has_compact_text
        from public.artifact_versions v;
  end if;
end;
$version_source$;

create temporary table plan_binding_search_rebuild on commit drop as
with versions as materialized (
  select id, artifact_id, number, markdown
    from pg_temp.plan_binding_version_text
   where strpos(stored_markdown, ':::plan_task{') > 0 or has_compact_text
)
select v.id, v.artifact_id, v.number, projected.markdown
  from versions v
 cross join lateral (select public.search_without_plan_bindings(v.markdown) as markdown offset 0) projected
 where projected.markdown is distinct from v.markdown;

update public.artifact_versions v
   set search = public.search_vector('', public.search_document_text(rebuild.markdown))
  from plan_binding_search_rebuild rebuild
 where v.id = rebuild.id;

-- The regular trigger also refreshes a whole version. This statement covers
-- a delta-backed latest version, whose artifact_versions.markdown is NULL.
update public.document_search d
   set search = v.search
  from plan_binding_search_rebuild rebuild
  join public.artifact_versions v on v.id = rebuild.id
 where d.artifact_id = rebuild.artifact_id and d.number = rebuild.number
   and d.search is distinct from v.search;

create temporary table plan_binding_primary_issues on commit drop as
select distinct a.issue_key, a.id as artifact_id
  from public.artifacts a
  join plan_binding_search_rebuild rebuild on rebuild.artifact_id = a.id
 where a.is_primary and a.issue_key is not null;

update public.issues i
   set search = public.issue_search_vector(i.key, i.title, (
     select v.markdown
       from pg_temp.plan_binding_version_text v where v.artifact_id = primary_doc.artifact_id
      order by v.number desc limit 1
   ))
  from plan_binding_primary_issues primary_doc where i.key = primary_doc.issue_key;

-- Refresh from the current version for every affected artifact. A queued
-- update may have moved document_search ahead of the shared search item.
update public.search_items s
   set text = public.search_text(a.name) || ' ' || public.search_text(a.slug) || E'\n' ||
              public.search_document_text(coalesce(v.markdown, '')),
       search = coalesce(d.search, ''::tsvector)
  from (select distinct artifact_id from plan_binding_search_rebuild) affected
  join public.artifacts a on a.id = affected.artifact_id
  join public.document_search d on d.artifact_id = a.id
  join pg_temp.plan_binding_version_text v on v.artifact_id = d.artifact_id and v.number = d.number
 where s.kind = 'document' and s.id = a.id::text;

update public.search_items s
   set text = public.search_text(i.key) || ' ' || public.search_text(i.title) || E'\n' ||
              public.search_document_text(coalesce(public.issue_embedding_spec(i.key), '')),
       search = coalesce(i.search, ''::tsvector)
  from public.issues i
  join plan_binding_primary_issues affected on i.key = affected.issue_key
 where s.kind = 'issue' and s.id = i.key;

-- Historical matching reads the row's stored vector even for compact issue
-- rows. Restore rebuilt rows to whole vectors, letting the sweeper narrow them
-- again from the new artifact vector.
with rebuilt as (
  update public.search_text_versions h
     set search = public.issue_search_vector(h.id, h.body, rebuild.markdown)
    from plan_binding_search_rebuild rebuild
   where h.kind = 'issue' and h.spec_artifact_id = rebuild.artifact_id and h.spec_version = rebuild.number
  returning h.id, h.event_seq
)
delete from public.search_text_versions_spec compact using rebuilt
 where compact.id = rebuilt.id and compact.event_seq = rebuilt.event_seq;

-- No legion-envoy-v58.0.2 session can read this migration's temporary view.
-- The migration creates it on this connection and drops it after its last use.
-- squawk-ignore ban-drop-view
drop view pg_temp.plan_binding_version_text;
