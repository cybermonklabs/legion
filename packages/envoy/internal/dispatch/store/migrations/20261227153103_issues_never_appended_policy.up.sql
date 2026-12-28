-- A request reads the rows of the projects that it sees. Every other role reads what it read before.
set local lock_timeout = '500ms';
lock table only "public"."issues_never_appended" in access exclusive mode nowait;
alter table only "public"."issues_never_appended" enable row level security;
create policy dispatch_row_security on "public"."issues_never_appended" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."issues_never_appended" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."issues_never_appended" to dispatch_open using (true) with check (true);
