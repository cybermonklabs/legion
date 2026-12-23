-- Class R-repo: request reads join these claims to their pull-request heads.
alter table public.merge_bot_pull_request_claims enable row level security;
create policy viewer on public.merge_bot_pull_request_claims for all to dispatch_app
	using (public.dispatch_rule_r_repo(repo)) with check (public.dispatch_rule_r_repo(repo));
create policy other_roles on public.merge_bot_pull_request_claims for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.merge_bot_pull_request_claims as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_r_repo(repo));
