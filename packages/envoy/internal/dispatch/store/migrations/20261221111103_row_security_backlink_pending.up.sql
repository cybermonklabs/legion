-- Pending invalidations can name items from any project. Request reads
-- consult them to reject stale counts, but the read login must not see them.
alter table public.backlink_pending enable row level security;
create policy viewer on public.backlink_pending for all to dispatch_app
	using (public.dispatch_rule_w())
	with check (public.dispatch_rule_w());
create policy other_roles on public.backlink_pending for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.backlink_pending as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
