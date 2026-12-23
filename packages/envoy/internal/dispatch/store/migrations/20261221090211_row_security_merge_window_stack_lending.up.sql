-- Stack lending is visible only through both issues once the issue-link
-- policy takes effect (class L). Until then the wrappers admit every row.
alter table public.merge_window_stack_lending enable row level security;
create policy viewer on public.merge_window_stack_lending for all to dispatch_app
	using (public.dispatch_rule_l(lower_issue, lender_issue))
	with check (public.dispatch_rule_l(lower_issue, lender_issue));
create policy other_roles on public.merge_window_stack_lending for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_window_stack_lending as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_l(lower_issue, lender_issue));
