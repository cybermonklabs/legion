set local lock_timeout = '500ms';
lock table only "public"."text_trees"
  in access exclusive mode nowait;
alter table only "public"."text_trees" enable row level security;
create policy dispatch_row_security on "public"."text_trees" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."text_trees" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."text_trees" from dispatch_app;
