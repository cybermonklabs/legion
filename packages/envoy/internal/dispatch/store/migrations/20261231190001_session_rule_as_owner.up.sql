-- 20261231190001_session_rule_as_owner.up.sql: the two functions of the session rule run as the tables' owner.
--
-- dispatch_app loses its right to two of the tables that they read, so 20261229080513 has them run as the owner.
-- 20261231030353 writes both anew without that. In a database that takes the files in their order, both would fail for a
-- request from that loss on.
--
-- Only the rights of two functions change. That locks no table.
alter function public.session_clause_visible(text, jsonb, boolean) security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.session_clause_visible(text, jsonb, boolean) from public;
grant execute on function public.session_clause_visible(text, jsonb, boolean) to dispatch_app;
alter function public.session_content_visible(text, jsonb) security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.session_content_visible(text, jsonb) from public;
grant execute on function public.session_content_visible(text, jsonb) to dispatch_app;
