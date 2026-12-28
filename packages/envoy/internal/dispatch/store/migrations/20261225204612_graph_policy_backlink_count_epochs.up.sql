<<<<<<< a1e1690b9f169dd82decaf54a11f955a42114bcb
-- Graph row policies restrict backlink_count_epochs without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."backlink_count_epochs" enable row level security;
create policy dispatch_row_security on "public"."backlink_count_epochs" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."backlink_count_epochs" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."backlink_count_epochs" from dispatch_app;
||||||| refs/scratch/i20now
=======
-- A request reads a row of backlink_count_epochs where it may read both its ends.
set local lock_timeout = '3s';
alter table only "public"."backlink_count_epochs" enable row level security;
create policy dispatch_row_security on "public"."backlink_count_epochs" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."backlink_count_epochs" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."backlink_count_epochs" from dispatch_app;
>>>>>>> c61646089d
