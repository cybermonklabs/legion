-- Request reads need the epoch to validate stored counts. Keep the read login
-- from observing invalidations across projects when its restricted policy takes effect.
alter table public.backlink_count_epochs enable row level security;
create policy viewer on public.backlink_count_epochs for all to dispatch_app
	using (public.dispatch_rule_w())
	with check (public.dispatch_rule_w());
create policy other_roles on public.backlink_count_epochs for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.backlink_count_epochs as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
