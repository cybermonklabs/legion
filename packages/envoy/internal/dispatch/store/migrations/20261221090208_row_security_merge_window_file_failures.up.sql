-- The background reconcile tracks failed pull request file reads (class X).
-- The wrappers admit every row until the restricted read-login policy takes effect.
alter table public.merge_window_file_failures enable row level security;
create policy viewer on public.merge_window_file_failures for all to dispatch_app
	using (public.dispatch_rule_x())
	with check (public.dispatch_rule_x());
create policy other_roles on public.merge_window_file_failures for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_window_file_failures as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_x());
