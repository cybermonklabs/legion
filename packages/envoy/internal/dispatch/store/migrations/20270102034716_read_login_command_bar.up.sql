-- The read login may not read the command bar while its rules are on. This rule takes the place of the older one on
-- the evidence of a run, in one transaction.
set local lock_timeout = '500ms';
lock table public.going_events,
  public.going_plan_landings,
  public.going_plan_rows,
  public.going_plans,
  public.going_request_posts,
  public.going_request_sources,
  public.going_requests,
  public.going_run_events,
  public.going_run_grants,
  public.going_run_steps,
  public.going_runs
  in access exclusive mode nowait;
create policy dispatch_read_login on public.going_events as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_events', false) and (select public.dispatch_reads_table('going_events', false)));
create policy dispatch_read_login on public.going_plan_landings as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_plan_landings', false) and (select public.dispatch_reads_table('going_plan_landings', false)));
create policy dispatch_read_login on public.going_plan_rows as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_plan_rows', false) and (select public.dispatch_reads_table('going_plan_rows', false)));
create policy dispatch_read_login on public.going_plans as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_plans', false) and (select public.dispatch_reads_table('going_plans', false)));
create policy dispatch_read_login on public.going_request_posts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_request_posts', false) and (select public.dispatch_reads_table('going_request_posts', false)));
create policy dispatch_read_login on public.going_request_sources as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_request_sources', false) and (select public.dispatch_reads_table('going_request_sources', false)));
create policy dispatch_read_login on public.going_requests as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_requests', false) and (select public.dispatch_reads_table('going_requests', false)));
create policy dispatch_read_login on public.going_run_events as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_run_events', false) and (select public.dispatch_reads_table('going_run_events', false)));
alter table only public.going_run_grants enable row level security;
create policy dispatch_every_row on public.going_run_grants using (true);
create policy dispatch_read_login on public.going_run_grants as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_run_grants', false) and (select public.dispatch_reads_table('going_run_grants', false)));
create policy dispatch_read_login on public.going_run_steps as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_run_steps', false) and (select public.dispatch_reads_table('going_run_steps', false)));
create policy dispatch_read_login on public.going_runs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('going_runs', false) and (select public.dispatch_reads_table('going_runs', false)));
drop policy dispatch_read_logins_evidence on public.going_events;
drop policy dispatch_read_logins_evidence on public.going_request_posts;
drop policy dispatch_read_logins_evidence on public.going_request_sources;
