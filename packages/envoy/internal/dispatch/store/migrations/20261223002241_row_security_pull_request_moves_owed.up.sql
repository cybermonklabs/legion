-- Class W: a head write queues a repository and pull request for the move worker.
alter table public.pull_request_moves_owed enable row level security;
create policy viewer on public.pull_request_moves_owed for all to dispatch_app
	using (public.dispatch_rule_w()) with check (public.dispatch_rule_w());
create policy other_roles on public.pull_request_moves_owed for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.pull_request_moves_owed as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_w());
