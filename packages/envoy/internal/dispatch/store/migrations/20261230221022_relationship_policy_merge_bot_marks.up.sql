-- A request reads a row of merge_bot_marks where it may read what the row is about.
set local lock_timeout = '3s';
alter table only "public"."merge_bot_marks" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_marks" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_marks" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."merge_bot_marks" from dispatch_app;
