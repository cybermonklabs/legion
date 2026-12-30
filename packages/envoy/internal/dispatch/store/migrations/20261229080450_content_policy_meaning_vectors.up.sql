-- Stored-key policies restrict meaning_vectors without locking another existing table.
set local lock_timeout = '500ms';
lock table "public"."meaning_vectors"
  in access exclusive mode nowait;
alter table only "public"."meaning_vectors" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."meaning_vectors" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."meaning_vectors" from dispatch_app;
alter table only "public"."meaning_vectors_default" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors_default" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."meaning_vectors_default" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."meaning_vectors_default" from dispatch_app;
