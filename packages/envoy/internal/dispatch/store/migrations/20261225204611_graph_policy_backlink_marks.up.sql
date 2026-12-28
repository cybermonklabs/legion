-- Graph row policies restrict backlink_marks without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."backlink_marks" enable row level security;
create policy dispatch_row_security on "public"."backlink_marks" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."backlink_marks" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."backlink_marks" from dispatch_app;
