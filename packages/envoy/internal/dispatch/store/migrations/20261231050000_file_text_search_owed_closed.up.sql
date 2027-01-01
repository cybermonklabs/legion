set local lock_timeout = '3s';
alter table only "public"."file_text_search_owed" enable row level security;
create policy dispatch_row_security on "public"."file_text_search_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."file_text_search_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."file_text_search_owed" from dispatch_app;
