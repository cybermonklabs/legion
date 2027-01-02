-- A row of these tables is read by who sees the project of each item that it names.
set local lock_timeout = '500ms';
lock table "public"."issue_resolved",
  "public"."priority_members"
  in access exclusive mode nowait;
alter table only "public"."issue_resolved" enable row level security;
create policy dispatch_row_security on "public"."issue_resolved" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issue_resolved" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."issue_resolved" to dispatch_open using (true) with check (true);
alter table only "public"."priority_members" enable row level security;
create policy dispatch_row_security on "public"."priority_members" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."priority_members" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."priority_members" to dispatch_open using (true) with check (true);
