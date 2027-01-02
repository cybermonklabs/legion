set local lock_timeout = '3s';
alter table only "public"."request_keys" enable row level security;
create policy dispatch_row_security on "public"."request_keys" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."request_keys" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."request_keys" from dispatch_app;
