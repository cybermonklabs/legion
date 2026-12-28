-- Only the start of a server reads or writes this record, as the owner of the tables, so no request reaches it.
set local lock_timeout = '500ms';
lock table only "public"."search_builtin_ranking" in access exclusive mode nowait;
alter table only "public"."search_builtin_ranking" enable row level security;
create policy dispatch_row_security on "public"."search_builtin_ranking" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."search_builtin_ranking" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on "public"."search_builtin_ranking" from dispatch_app;
