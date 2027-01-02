set local lock_timeout = '1s';
alter table only "public"."search_term_queue" enable row level security;
create policy dispatch_row_security on "public"."search_term_queue" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_term_queue" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_term_queue" from dispatch_app;
