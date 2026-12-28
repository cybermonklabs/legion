-- Stored-key policies restrict embeddings_project_key_backfill without locking another existing table.
set local lock_timeout = '3s';
alter table only "public"."embeddings_project_key_backfill" enable row level security;
create policy dispatch_row_security on "public"."embeddings_project_key_backfill" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."embeddings_project_key_backfill" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."embeddings_project_key_backfill" from dispatch_app;
