-- The server alone reads and writes these records of its delivery work, as their owner.
set local lock_timeout = '500ms';
lock table "public"."delivery_changes_pending",
  "public"."delivery_session_group_members",
  "public"."delivery_session_groups",
  "public"."delivery_settings",
  "public"."pull_request_deploys",
  "public"."pull_request_texts"
  in access exclusive mode nowait;
alter table only "public"."delivery_changes_pending" enable row level security;
create policy dispatch_row_security on "public"."delivery_changes_pending" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_changes_pending" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."delivery_changes_pending" from dispatch_app;
alter table only "public"."delivery_session_group_members" enable row level security;
create policy dispatch_row_security on "public"."delivery_session_group_members" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_session_group_members" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."delivery_session_group_members" from dispatch_app;
alter table only "public"."delivery_session_groups" enable row level security;
create policy dispatch_row_security on "public"."delivery_session_groups" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_session_groups" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."delivery_session_groups" from dispatch_app;
alter table only "public"."delivery_settings" enable row level security;
create policy dispatch_row_security on "public"."delivery_settings" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."delivery_settings" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."delivery_settings" from dispatch_app;
alter table only "public"."pull_request_deploys" enable row level security;
create policy dispatch_row_security on "public"."pull_request_deploys" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."pull_request_deploys" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."pull_request_deploys" from dispatch_app;
alter table only "public"."pull_request_texts" enable row level security;
create policy dispatch_row_security on "public"."pull_request_texts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."pull_request_texts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."pull_request_texts" from dispatch_app;
