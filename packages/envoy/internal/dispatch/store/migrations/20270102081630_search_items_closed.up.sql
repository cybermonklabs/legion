set local lock_timeout = '500ms';
lock table "public"."search_item_lengths",
  "public"."search_items",
  "public"."search_items_bm25_terms",
  "public"."search_items_queue",
  "public"."search_items_unwritten",
  "public"."search_word_counts",
  "public"."search_word_projects"
  in access exclusive mode nowait;
alter table only "public"."search_item_lengths" enable row level security;
create policy dispatch_row_security on "public"."search_item_lengths" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_item_lengths" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_item_lengths" from dispatch_app;
alter table only "public"."search_items" enable row level security;
create policy dispatch_row_security on "public"."search_items" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_items" from dispatch_app;
alter table only "public"."search_items_bm25_terms" enable row level security;
create policy dispatch_row_security on "public"."search_items_bm25_terms" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_bm25_terms" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_items_bm25_terms" from dispatch_app;
alter table only "public"."search_items_queue" enable row level security;
create policy dispatch_row_security on "public"."search_items_queue" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_queue" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_items_queue" from dispatch_app;
alter table only "public"."search_items_unwritten" enable row level security;
create policy dispatch_row_security on "public"."search_items_unwritten" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_items_unwritten" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_items_unwritten" from dispatch_app;
alter table only "public"."search_word_counts" enable row level security;
create policy dispatch_row_security on "public"."search_word_counts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_word_counts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_word_counts" from dispatch_app;
alter table only "public"."search_word_projects" enable row level security;
create policy dispatch_row_security on "public"."search_word_projects" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_word_projects" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_word_projects" from dispatch_app;
