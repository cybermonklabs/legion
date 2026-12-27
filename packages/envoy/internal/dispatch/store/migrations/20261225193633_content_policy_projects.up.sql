-- Stored-key policies restrict projects without locking another existing table.
set local lock_timeout = '500ms';
alter table only "public"."projects" enable row level security;
create policy dispatch_row_security on "public"."projects" to dispatch_app using ((("key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "key" in (select unnest((select public.dispatch_viewer_projects()))) or ("key" is null and ((select public.dispatch_viewer_open()))))) with check ((("key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "key" in (select unnest((select public.dispatch_viewer_projects()))) or ("key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."projects" using (not (select public.dispatch_request_role()));
