-- Request reads use stored ask counts. The read login must not see ask ids,
-- cross-project totals or per-reader deltas.
alter table public.backlink_counts enable row level security;
create policy viewer on public.backlink_counts for all to dispatch_app
	using (public.dispatch_rule_w())
	with check (public.dispatch_rule_w());
create policy other_roles on public.backlink_counts for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.backlink_counts as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
