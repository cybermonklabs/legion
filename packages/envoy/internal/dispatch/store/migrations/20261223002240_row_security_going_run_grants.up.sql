-- Class W: the run authorization check reads identity and grant metadata.
alter table public.going_run_grants enable row level security;
create policy viewer on public.going_run_grants for all to dispatch_app
	using (public.dispatch_rule_w()) with check (public.dispatch_rule_w());
create policy other_roles on public.going_run_grants for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.going_run_grants as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
