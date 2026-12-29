-- These queues name texts whose references a worker reads again. Triggers fill them and a save settles them as their owner, so no request needs a right on them.
set local lock_timeout = '500ms';
lock table "public"."refs_decisions_forms_owed",
  "public"."refs_decisions_forms_seed_owed",
  "public"."refs_forms_owed",
  "public"."refs_grammar_owed",
  "public"."refs_one_source_owed",
  "public"."refs_one_source_seed_owed",
  "public"."refs_result_forms_owed",
  "public"."refs_store_forms_owed"
  in access exclusive mode nowait;
alter table only "public"."refs_decisions_forms_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_decisions_forms_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_decisions_forms_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_decisions_forms_owed" from dispatch_app;
alter table only "public"."refs_decisions_forms_seed_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_decisions_forms_seed_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_decisions_forms_seed_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_decisions_forms_seed_owed" from dispatch_app;
alter table only "public"."refs_forms_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_forms_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_forms_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_forms_owed" from dispatch_app;
alter table only "public"."refs_grammar_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_grammar_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_grammar_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_grammar_owed" from dispatch_app;
alter table only "public"."refs_one_source_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_one_source_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_one_source_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_one_source_owed" from dispatch_app;
alter table only "public"."refs_one_source_seed_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_one_source_seed_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_one_source_seed_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_one_source_seed_owed" from dispatch_app;
alter table only "public"."refs_result_forms_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_result_forms_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_result_forms_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_result_forms_owed" from dispatch_app;
alter table only "public"."refs_store_forms_owed" enable row level security;
create policy dispatch_row_security on "public"."refs_store_forms_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."refs_store_forms_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."refs_store_forms_owed" from dispatch_app;
