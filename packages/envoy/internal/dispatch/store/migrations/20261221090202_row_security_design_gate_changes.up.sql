-- Each design-gate change belongs to the issue it records (class I). The
-- wrappers admit every row until the issue policy changes.
alter table public.design_gate_changes enable row level security;
create policy viewer on public.design_gate_changes for all to dispatch_app
	using (public.dispatch_rule_i(issue))
	with check (public.dispatch_rule_i(issue));
create policy other_roles on public.design_gate_changes for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.design_gate_changes as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_i(issue));
