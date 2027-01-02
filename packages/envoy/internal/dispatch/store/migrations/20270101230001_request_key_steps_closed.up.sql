set local lock_timeout = '3s';
alter table only "public"."request_key_steps" enable row level security;
create policy dispatch_row_security on "public"."request_key_steps" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."request_key_steps" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."request_key_steps" from dispatch_app;
