-- The decisions route reads this journal by repository (class R-repo). The
-- wrappers admit every row until the repository policy changes.
alter table public.merge_window_events enable row level security;
create policy viewer on public.merge_window_events for all to dispatch_app
	using (public.dispatch_rule_r_repo(repo))
	with check (public.dispatch_rule_r_repo(repo));
create policy other_roles on public.merge_window_events for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_window_events as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_r_repo(repo));
