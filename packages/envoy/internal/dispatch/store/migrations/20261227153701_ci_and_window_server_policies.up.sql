-- The server reads and writes these tables for its own work, as their owner. A request learns from them only what a function
-- or a read under an owner rule answers for one head or one file list.
set local lock_timeout = '500ms';
lock table only "public"."ci_lane_covers" in access exclusive mode nowait;
alter table only "public"."ci_lane_covers" enable row level security;
create policy dispatch_row_security on "public"."ci_lane_covers" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."ci_lane_covers" from dispatch_app;
create policy dispatch_other_roles on "public"."ci_lane_covers" using (not (select public.dispatch_request_role()));
lock table only "public"."ci_receipt_debts" in access exclusive mode nowait;
alter table only "public"."ci_receipt_debts" enable row level security;
create policy dispatch_row_security on "public"."ci_receipt_debts" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."ci_receipt_debts" from dispatch_app;
create policy dispatch_other_roles on "public"."ci_receipt_debts" using (not (select public.dispatch_request_role()));
lock table only "public"."merge_window_base_force_pushes" in access exclusive mode nowait;
alter table only "public"."merge_window_base_force_pushes" enable row level security;
create policy dispatch_row_security on "public"."merge_window_base_force_pushes" to dispatch_app using (false) with check (false);
revoke select, insert, update, delete on "public"."merge_window_base_force_pushes" from dispatch_app;
create policy dispatch_other_roles on "public"."merge_window_base_force_pushes" using (not (select public.dispatch_request_role()));
