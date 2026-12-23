-- Class GR: saved model steps and tool results belong to the run.
alter table public.going_run_steps enable row level security;
create policy viewer on public.going_run_steps for all to dispatch_app
	using (public.dispatch_rule_gr(run_id)) with check (public.dispatch_rule_gr(run_id));
create policy other_roles on public.going_run_steps for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.going_run_steps as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_gr(run_id));
