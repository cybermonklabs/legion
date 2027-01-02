set local lock_timeout = '3s';
alter table only "public"."search_items_bm25_terms" enable row level security;
create policy dispatch_row_security on "public"."search_items_bm25_terms" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_bm25_terms" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_items_bm25_terms" from dispatch_app;
