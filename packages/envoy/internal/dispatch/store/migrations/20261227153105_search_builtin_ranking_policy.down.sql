set local lock_timeout = '500ms';
lock table only "public"."search_builtin_ranking" in access exclusive mode nowait;
drop policy dispatch_other_roles on "public"."search_builtin_ranking";
drop policy dispatch_row_security on "public"."search_builtin_ranking";
alter table only "public"."search_builtin_ranking" disable row level security;
grant select, insert, update, delete on "public"."search_builtin_ranking" to dispatch_app, dispatch_open;
