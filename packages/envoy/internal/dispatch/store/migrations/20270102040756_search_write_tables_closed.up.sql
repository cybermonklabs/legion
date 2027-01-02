set local lock_timeout = '500ms';
lock table "public"."search_term_queue",
  "public"."search_upkeep_mark_texts",
  "public"."search_upkeep_marks",
  "public"."search_upkeep_state",
  "public"."search_upkeep_window_ages"
  in access exclusive mode nowait;
alter table only "public"."search_term_queue" enable row level security;
create policy dispatch_row_security on "public"."search_term_queue" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_term_queue" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_term_queue" from dispatch_app;
alter table only "public"."search_upkeep_mark_texts" enable row level security;
create policy dispatch_row_security on "public"."search_upkeep_mark_texts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_upkeep_mark_texts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_upkeep_mark_texts" from dispatch_app;
alter table only "public"."search_upkeep_marks" enable row level security;
create policy dispatch_row_security on "public"."search_upkeep_marks" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_upkeep_marks" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_upkeep_marks" from dispatch_app;
alter table only "public"."search_upkeep_state" enable row level security;
create policy dispatch_row_security on "public"."search_upkeep_state" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_upkeep_state" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_upkeep_state" from dispatch_app;
alter table only "public"."search_upkeep_window_ages" enable row level security;
create policy dispatch_row_security on "public"."search_upkeep_window_ages" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_upkeep_window_ages" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."search_upkeep_window_ages" from dispatch_app;
