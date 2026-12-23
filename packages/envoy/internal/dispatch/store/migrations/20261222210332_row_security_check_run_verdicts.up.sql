-- Class X: the check publisher stores verdicts keyed by repository, head and check.
alter table public.check_run_verdicts enable row level security;
create policy viewer on public.check_run_verdicts for all to dispatch_app
	using (public.dispatch_rule_x()) with check (public.dispatch_rule_x());
create policy other_roles on public.check_run_verdicts for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.check_run_verdicts as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
