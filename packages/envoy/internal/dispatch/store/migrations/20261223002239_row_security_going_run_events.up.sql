-- Class GR: saved frames belong to the run and may hold project content.
alter table public.going_run_events enable row level security;
create policy viewer on public.going_run_events for all to dispatch_app
	using (public.dispatch_rule_gr(run_id)) with check (public.dispatch_rule_gr(run_id));
create policy other_roles on public.going_run_events for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.going_run_events as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_gr(run_id));
