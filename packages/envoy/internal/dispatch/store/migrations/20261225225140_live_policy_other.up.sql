-- The outbox alone reads and writes what no session took, as the server's own work.
set local lock_timeout = '3s';
alter table only "public"."outbox_role_undelivered_notes" enable row level security;
create policy dispatch_row_security on "public"."outbox_role_undelivered_notes" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."outbox_role_undelivered_notes" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."outbox_role_undelivered_notes" from dispatch_app;
