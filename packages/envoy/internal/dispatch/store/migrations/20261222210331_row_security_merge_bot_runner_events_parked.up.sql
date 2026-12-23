-- Class X: only the runner consumer parks and replays the payload and error bytes.
alter table public.merge_bot_runner_events_parked enable row level security;
create policy viewer on public.merge_bot_runner_events_parked for all to dispatch_app
	using (public.dispatch_rule_x()) with check (public.dispatch_rule_x());
create policy other_roles on public.merge_bot_runner_events_parked for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_bot_runner_events_parked as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
