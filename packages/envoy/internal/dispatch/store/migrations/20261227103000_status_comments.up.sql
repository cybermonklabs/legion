-- The statement that ranks a search's keyword candidates runs as the tables' owner, so it reads no table itself. This
-- function gives it the ids and the bodies of the status comments that the caller's policy admits.
create function public.dispatch_status_comments() returns table (id uuid, body text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id, t.body
    from public.comments t
   where ((t.author->>'kind' = 'system' and t.author->>'id' = 'parent-status-rule') is true)
     and t.deleted_at is null
     and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
$$;
revoke all on function public.dispatch_status_comments() from public;
grant execute on function public.dispatch_status_comments() to dispatch_app;
