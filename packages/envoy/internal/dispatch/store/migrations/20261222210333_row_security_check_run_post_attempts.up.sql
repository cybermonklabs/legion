-- Class X: the check publisher stores write attempts that can name a repository and head.
alter table public.check_run_post_attempts enable row level security;
create policy viewer on public.check_run_post_attempts for all to dispatch_app
	using (public.dispatch_rule_x()) with check (public.dispatch_rule_x());
create policy other_roles on public.check_run_post_attempts for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.check_run_post_attempts as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
