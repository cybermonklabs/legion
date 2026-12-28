<<<<<<< a1e1690b9f169dd82decaf54a11f955a42114bcb
-- Graph row policies restrict workflow_nodes without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."workflow_nodes" enable row level security;
create policy dispatch_row_security on "public"."workflow_nodes" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."workflow_nodes" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."workflow_nodes" to dispatch_open using (true) with check (true);
||||||| refs/scratch/i20now
=======
-- A request reads a row of workflow_nodes where it may read both its ends.
set local lock_timeout = '3s';
alter table only "public"."workflow_nodes" enable row level security;
create policy dispatch_row_security on "public"."workflow_nodes" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."workflow_nodes" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."workflow_nodes" to dispatch_open using (true) with check (true);
>>>>>>> c61646089d
