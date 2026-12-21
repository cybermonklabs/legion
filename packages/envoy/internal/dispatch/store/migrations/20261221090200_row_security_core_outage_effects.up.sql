-- Outage effects belong to their project (class P). The wrappers admit every
-- row until the project policy changes; older servers still write as the owner.
alter table public.core_outage_effects enable row level security;
create policy viewer on public.core_outage_effects for all to dispatch_app
	using (public.dispatch_rule_p(project))
	with check (public.dispatch_rule_p(project));
create policy other_roles on public.core_outage_effects for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.core_outage_effects as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_p(project));
