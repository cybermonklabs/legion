set local lock_timeout = '500ms';
lock table "public"."workflow_step_fill",
  "public"."workflow_step_order"
  in access exclusive mode nowait;
alter table only "public"."workflow_step_fill" enable row level security;
create policy dispatch_row_security on "public"."workflow_step_fill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."workflow_step_fill" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."workflow_step_fill" from dispatch_app;
alter table only "public"."workflow_step_order" enable row level security;
create policy dispatch_row_security on "public"."workflow_step_order" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open()))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and ((select public.dispatch_viewer_open())))));
create policy dispatch_other_roles on "public"."workflow_step_order" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."workflow_step_order" to dispatch_open using (true) with check (true);
