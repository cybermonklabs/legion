set local lock_timeout = '500ms';
lock table "public"."search_term_stats",
  "public"."search_term_totals",
  "public"."search_upkeep_counts",
  "public"."search_upkeep_issues"
  in access exclusive mode nowait;
alter table only "public"."search_term_stats" enable row level security;
create policy dispatch_row_security on "public"."search_term_stats" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_term_stats" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_term_stats" from dispatch_app;
alter table only "public"."search_term_totals" enable row level security;
create policy dispatch_row_security on "public"."search_term_totals" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_term_totals" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_term_totals" from dispatch_app;
alter table only "public"."search_upkeep_counts" enable row level security;
create policy dispatch_row_security on "public"."search_upkeep_counts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_upkeep_counts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_upkeep_counts" from dispatch_app;
alter table only "public"."search_upkeep_issues" enable row level security;
create policy dispatch_row_security on "public"."search_upkeep_issues" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_upkeep_issues" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_upkeep_issues" from dispatch_app;
