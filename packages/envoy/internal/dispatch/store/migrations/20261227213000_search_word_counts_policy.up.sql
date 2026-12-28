-- A count takes in every item of its project. Only the server's own work and the triggers of search_items use these
-- tables and the function that writes them, as their owner, so no request reaches them.
set local lock_timeout = '500ms';
lock table only "public"."search_word_counts" in access exclusive mode nowait;
lock table only "public"."search_word_projects" in access exclusive mode nowait;
alter table only "public"."search_word_counts" enable row level security;
create policy dispatch_row_security on "public"."search_word_counts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_word_counts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on "public"."search_word_counts" from dispatch_app;
alter table only "public"."search_word_projects" enable row level security;
create policy dispatch_row_security on "public"."search_word_projects" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_word_projects" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on "public"."search_word_projects" from dispatch_app;
revoke all on function public.search_word_counts_add(text[], tsvector[], integer[]) from public;
