-- Stored-key policies restrict issue_component_members without locking another existing table.
set local lock_timeout = '500ms';
alter table only "public"."issue_component_members" enable row level security;
create policy dispatch_row_security on "public"."issue_component_members" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issue_component_members" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."issue_component_members" to dispatch_open using (true) with check (true);
