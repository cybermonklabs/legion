set local lock_timeout = '500ms';
lock table "public"."person_node_hours",
  "public"."person_node_notes",
  "public"."person_nodes"
  in access exclusive mode nowait;
alter table only "public"."person_node_hours" enable row level security;
create policy dispatch_row_security on "public"."person_node_hours" to dispatch_app using ((select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) with check ((select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)));
create policy dispatch_other_roles on "public"."person_node_hours" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."person_node_hours" to dispatch_open using (true) with check (true);
revoke insert, update, delete on "public"."person_node_hours" from dispatch_app;
alter table only "public"."person_node_notes" enable row level security;
create policy dispatch_row_security on "public"."person_node_notes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."person_node_notes" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."person_node_notes" from dispatch_app;
alter table only "public"."person_nodes" enable row level security;
create policy dispatch_row_security on "public"."person_nodes" to dispatch_app using ((select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) with check ((select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true)));
create policy dispatch_other_roles on "public"."person_nodes" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."person_nodes" to dispatch_open using (true) with check (true);
revoke insert, update, delete on "public"."person_nodes" from dispatch_app;
