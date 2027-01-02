-- 20270103000002_comment_block_refs_server_only.up.sql: no request reads or writes comment_block_refs any more, since text_links holds the links.
--
-- The functions that keep this table right run as its owner, and each other login reads it as before.
set local lock_timeout = '500ms';
alter table only "public"."comment_block_refs" enable row level security;
create policy dispatch_row_security on "public"."comment_block_refs" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."comment_block_refs" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."comment_block_refs" from dispatch_app;
