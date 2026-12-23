-- Class W: write triggers queue issue keys for task progress reconciliation.
alter table public.task_progress_owed enable row level security;
create policy viewer on public.task_progress_owed for all to dispatch_app
	using (public.dispatch_rule_w()) with check (public.dispatch_rule_w());
create policy other_roles on public.task_progress_owed for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.task_progress_owed as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
