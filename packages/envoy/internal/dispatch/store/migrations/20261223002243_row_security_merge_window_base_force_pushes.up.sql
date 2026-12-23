-- Class W: file-list freshness uses internal state keyed by repository and ref.
alter table public.merge_window_base_force_pushes enable row level security;
create policy viewer on public.merge_window_base_force_pushes for all to dispatch_app
	using (public.dispatch_rule_w()) with check (public.dispatch_rule_w());
create policy other_roles on public.merge_window_base_force_pushes for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_window_base_force_pushes as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
