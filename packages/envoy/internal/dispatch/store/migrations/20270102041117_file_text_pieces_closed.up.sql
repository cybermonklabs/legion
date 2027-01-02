set local lock_timeout = '500ms';
lock table "public"."file_text_pieces",
  "public"."file_text_pieces_owed"
  in access exclusive mode nowait;
alter table only "public"."file_text_pieces" enable row level security;
create policy dispatch_row_security on "public"."file_text_pieces" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."file_text_pieces" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."file_text_pieces" from dispatch_app;
alter table only "public"."file_text_pieces_owed" enable row level security;
create policy dispatch_row_security on "public"."file_text_pieces_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."file_text_pieces_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."file_text_pieces_owed" from dispatch_app;
