set local lock_timeout = '500ms';
lock table "public"."artifact_version_pass_owed",
  "public"."embedding_queue",
  "public"."meaning_vectors_fill",
  "public"."reference_excerpt_backoff"
  in access exclusive mode nowait;
alter table only "public"."artifact_version_pass_owed" enable row level security;
create policy dispatch_row_security on "public"."artifact_version_pass_owed" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."artifact_version_pass_owed" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."artifact_version_pass_owed" from dispatch_app;
alter table only "public"."embedding_queue" enable row level security;
create policy dispatch_row_security on "public"."embedding_queue" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."embedding_queue" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."embedding_queue" from dispatch_app;
alter table only "public"."meaning_vectors_fill" enable row level security;
create policy dispatch_row_security on "public"."meaning_vectors_fill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."meaning_vectors_fill" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."meaning_vectors_fill" from dispatch_app;
alter table only "public"."reference_excerpt_backoff" enable row level security;
create policy dispatch_row_security on "public"."reference_excerpt_backoff" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."reference_excerpt_backoff" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."reference_excerpt_backoff" from dispatch_app;
