-- Stored-key policies restrict legion_fences without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."legion_fences" enable row level security;
create policy dispatch_row_security on "public"."legion_fences" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."legion_fences" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."legion_fences" to dispatch_open using (true) with check (true);
