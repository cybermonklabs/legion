-- Install class W on the partitioned parent, after the migration that creates it.
-- ALTER TABLE ENABLE ROW LEVEL SECURITY does not recurse into children.
-- A query that names a child directly uses that child's own policies.
alter table only public.text_trees enable row level security;
create policy viewer on public.text_trees for all to dispatch_app
	using (public.dispatch_rule_w()) with check (public.dispatch_rule_w());
create policy other_roles on public.text_trees for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.text_trees as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
