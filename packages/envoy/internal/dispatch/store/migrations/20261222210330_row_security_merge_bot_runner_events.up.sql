-- Class X: the runner consumer tracks which individual runs it has applied.
alter table public.merge_bot_runner_events enable row level security;
create policy viewer on public.merge_bot_runner_events for all to dispatch_app
	using (public.dispatch_rule_x()) with check (public.dispatch_rule_x());
create policy other_roles on public.merge_bot_runner_events for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_bot_runner_events as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
