create function public.dispatch_ask_search_keys(condition tsquery, project text, most integer) returns table (id uuid, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, t.ctid
    from public.asks t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
   limit most
$$;
revoke all on function public.dispatch_ask_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_ask_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_comment_search_keys(condition tsquery, project text, most integer) returns table (id uuid, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, t.ctid
    from public.comments t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
     and not (((t.author->>'kind' = 'system' and t.author->>'id' = 'parent-status-rule') is true)
       and not (select public.dispatch_search_sees_every_project()))
   limit most
$$;
revoke all on function public.dispatch_comment_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_comment_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_document_search_keys(condition tsquery, project text, most integer) returns table (artifact_id uuid, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.artifact_id, t.ctid
    from public.document_search t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null and t.owner is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))))
   limit most
$$;
revoke all on function public.dispatch_document_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_document_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_message_search_keys(condition tsquery, project text, most integer) returns table (id uuid, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, t.ctid
    from public.messages t
   where t.search @@ condition
     and (project is null or t.project_key = project or ((t.project_key is null and t.owner is null) or t.target_project_keys is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "t"."target_project_keys" and array_position("t"."target_project_keys", null) is null) or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
   limit most
$$;
revoke all on function public.dispatch_message_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_message_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_text_version_search_keys(condition tsquery, project text, most integer) returns table (kind text, id text, event_seq integer, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.kind, t.id, t.event_seq, t.ctid
    from public.search_text_versions t
   where t.search @@ condition
     and (project is null or t.subject_project = project or ((t.subject_project is null) or t.target_project_keys is null))
     and ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."subject_project" is null and ((select public.dispatch_viewer_open())))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "t"."target_project_keys" and array_position("t"."target_project_keys", null) is null)) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
   limit most
$$;
revoke all on function public.dispatch_text_version_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_text_version_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_every_search_item_readable() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select not (select public.dispatch_privacy_active())
     and not exists (select from public.people p where p.member_kind is distinct from 'full')
$$;
revoke all on function public.dispatch_every_search_item_readable() from public;
grant execute on function public.dispatch_every_search_item_readable() to dispatch_app;
