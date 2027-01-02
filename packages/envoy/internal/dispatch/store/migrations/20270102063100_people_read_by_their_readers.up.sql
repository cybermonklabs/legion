-- Of people, a limited member reads their own row alone, and so does an agent or a token that acts for them. Every other
-- reader reads each row. A request reads the email, the name and the member kind, and writes nothing: sign-ins, sessions
-- and the list of members work on the server's own pool.
--
-- A column that a request has to read later needs a grant of its own.
--
-- Most requests read people, so this file locks no other table, and gives way after half a second. The runner tries again.
set local lock_timeout = '500ms';
alter table only "public"."people" enable row level security;
create policy dispatch_row_security on "public"."people" for SELECT to dispatch_app using ((select public.dispatch_viewer_open()) or email = (select public.dispatch_viewer_person()));
create policy dispatch_other_roles on "public"."people" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."people" to dispatch_open using (true) with check (true);
revoke select, insert, update, delete on "public"."people" from dispatch_app;
grant select (email, name, member_kind) on "public"."people" to dispatch_app;
