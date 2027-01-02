set local lock_timeout = '500ms';
lock table "public"."controller_delivery_claim_changes",
  "public"."controller_delivery_epochs",
  "public"."controller_delivery_memberships",
  "public"."controller_delivery_reservations",
  "public"."historical_dispatch_mail",
  "public"."outbox_architect_acceptances",
  "public"."outbox_architect_returns",
  "public"."outbox_controller_feeds",
  "public"."outbox_marked_role_copy_expiries"
  in access exclusive mode nowait;
alter table only "public"."controller_delivery_claim_changes" enable row level security;
create policy dispatch_row_security on "public"."controller_delivery_claim_changes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."controller_delivery_claim_changes" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."controller_delivery_claim_changes" from dispatch_app;
alter table only "public"."controller_delivery_epochs" enable row level security;
create policy dispatch_row_security on "public"."controller_delivery_epochs" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."controller_delivery_epochs" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."controller_delivery_epochs" from dispatch_app;
alter table only "public"."controller_delivery_memberships" enable row level security;
create policy dispatch_row_security on "public"."controller_delivery_memberships" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."controller_delivery_memberships" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."controller_delivery_memberships" from dispatch_app;
alter table only "public"."controller_delivery_reservations" enable row level security;
create policy dispatch_row_security on "public"."controller_delivery_reservations" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."controller_delivery_reservations" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."controller_delivery_reservations" from dispatch_app;
alter table only "public"."historical_dispatch_mail" enable row level security;
create policy dispatch_row_security on "public"."historical_dispatch_mail" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."historical_dispatch_mail" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."historical_dispatch_mail" from dispatch_app;
alter table only "public"."outbox_architect_acceptances" enable row level security;
create policy dispatch_row_security on "public"."outbox_architect_acceptances" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."outbox_architect_acceptances" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."outbox_architect_acceptances" from dispatch_app;
alter table only "public"."outbox_architect_returns" enable row level security;
create policy dispatch_row_security on "public"."outbox_architect_returns" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."outbox_architect_returns" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."outbox_architect_returns" from dispatch_app;
alter table only "public"."outbox_controller_feeds" enable row level security;
create policy dispatch_row_security on "public"."outbox_controller_feeds" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."outbox_controller_feeds" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."outbox_controller_feeds" from dispatch_app;
alter table only "public"."outbox_marked_role_copy_expiries" enable row level security;
create policy dispatch_row_security on "public"."outbox_marked_role_copy_expiries" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."outbox_marked_role_copy_expiries" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."outbox_marked_role_copy_expiries" from dispatch_app;
