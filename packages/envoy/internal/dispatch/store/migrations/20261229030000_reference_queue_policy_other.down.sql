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
drop policy dispatch_other_roles on "public"."refs_decisions_forms_owed";
drop policy dispatch_row_security on "public"."refs_decisions_forms_owed";
alter table only "public"."refs_decisions_forms_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_decisions_forms_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_decisions_forms_seed_owed";
drop policy dispatch_row_security on "public"."refs_decisions_forms_seed_owed";
alter table only "public"."refs_decisions_forms_seed_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_decisions_forms_seed_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_forms_owed";
drop policy dispatch_row_security on "public"."refs_forms_owed";
alter table only "public"."refs_forms_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_forms_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_grammar_owed";
drop policy dispatch_row_security on "public"."refs_grammar_owed";
alter table only "public"."refs_grammar_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_grammar_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_one_source_owed";
drop policy dispatch_row_security on "public"."refs_one_source_owed";
alter table only "public"."refs_one_source_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_one_source_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_one_source_seed_owed";
drop policy dispatch_row_security on "public"."refs_one_source_seed_owed";
alter table only "public"."refs_one_source_seed_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_one_source_seed_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_result_forms_owed";
drop policy dispatch_row_security on "public"."refs_result_forms_owed";
alter table only "public"."refs_result_forms_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_result_forms_owed" to dispatch_app, dispatch_open;
drop policy dispatch_other_roles on "public"."refs_store_forms_owed";
drop policy dispatch_row_security on "public"."refs_store_forms_owed";
alter table only "public"."refs_store_forms_owed" disable row level security;
grant select, insert, update, delete on "public"."refs_store_forms_owed" to dispatch_app, dispatch_open;
