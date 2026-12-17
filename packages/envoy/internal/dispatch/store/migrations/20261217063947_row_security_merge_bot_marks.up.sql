-- 20261217063947_row_security_merge_bot_marks.up.sql — row security on public.merge_bot_marks, admitting every row.
--
-- public.merge_bot_marks is class X of store.RowSecurityClasses, as the four tables it takes the
-- place of are. Its policies call public.dispatch_rule_x() and public.dispatch_limited_rule_x(),
-- which take no column: the request role reads and writes every row of a class-X table as it does
-- on main, and dispatch_rule_x() stays `select true`. Slice 11 gives dispatch_limited_rule_x() the
-- body `select false`, which is what hides the table from the read login; until then it admits
-- every row.
--
-- viewer names dispatch_app alone, so no other role ever evaluates a request's rule, and a function
-- in a policy expression is checked for EXECUTE against the querying role. other_roles admits every
-- statement that is not the request role's, so the owner, the release before this one and the read
-- login read and write as they do. limited_reader is restrictive and for select alone, to
-- dispatch_row_limited, the role the read login is a member of.
--
-- This enables row security and makes three policies on a table the migration before made. It
-- reads, rewrites and refuses no row. Rollback is an image rollback.
alter table public.merge_bot_marks enable row level security;
create policy viewer on public.merge_bot_marks for all to dispatch_app
	using (public.dispatch_rule_x())
	with check (public.dispatch_rule_x());
create policy other_roles on public.merge_bot_marks for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_bot_marks as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
