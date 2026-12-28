-- Stored-key policies restrict doc_settlements_pending without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."doc_settlements_pending" enable row level security;
create policy dispatch_row_security on "public"."doc_settlements_pending" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."doc_settlements_pending" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."doc_settlements_pending" from dispatch_app;
