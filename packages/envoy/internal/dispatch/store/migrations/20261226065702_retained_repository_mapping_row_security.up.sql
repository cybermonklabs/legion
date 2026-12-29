-- Retained repository mappings use their own stored project without authorizing repository descendants.
set local lock_timeout = '3s';
alter table only "public"."repo_projects" enable row level security;
create policy dispatch_row_security on "public"."repo_projects" to dispatch_app using ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project" is null and ((select public.dispatch_viewer_open()))))) with check ((("project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."repo_projects" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."repo_projects" to dispatch_open using (true) with check (true);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project") on "public"."repo_projects" to dispatch_reader;
  end if;
end
$$;
