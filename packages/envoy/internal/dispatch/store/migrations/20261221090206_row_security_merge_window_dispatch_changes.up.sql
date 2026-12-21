-- The journal queue names issues and repositories and accepts inserts from
-- request triggers. Keep that path open and withhold its rows from the read
-- login when the restricted policy takes effect (class W).
alter table public.merge_window_dispatch_changes enable row level security;
create policy viewer on public.merge_window_dispatch_changes for all to dispatch_app
	using (public.dispatch_rule_w())
	with check (public.dispatch_rule_w());
create policy other_roles on public.merge_window_dispatch_changes for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_window_dispatch_changes as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
