-- The server reads and writes merge_window_base_force_pushes for its own work, as its owner. A request learns from it only what a function or a read under an owner rule answers for one file list.
set local lock_timeout = '3s';
alter table only "public"."merge_window_base_force_pushes" enable row level security;
create policy dispatch_row_security on "public"."merge_window_base_force_pushes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_window_base_force_pushes" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."merge_window_base_force_pushes" from dispatch_app;
