-- Class X: the CI intake keeps failed payloads and error text for replay.
alter table public.ci_event_parked enable row level security;
create policy viewer on public.ci_event_parked for all to dispatch_app
	using (public.dispatch_rule_x()) with check (public.dispatch_rule_x());
create policy other_roles on public.ci_event_parked for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.ci_event_parked as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
