-- Class GR: the command, context and answer belong to the run's owner.
alter table public.going_runs enable row level security;
create policy viewer on public.going_runs for all to dispatch_app
	using (public.dispatch_rule_gr(id)) with check (public.dispatch_rule_gr(id));
create policy other_roles on public.going_runs for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.going_runs as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_gr(id));
