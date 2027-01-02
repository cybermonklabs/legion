-- The read login may not read pull_request_window_facts while a project is private or being made private.
set local lock_timeout = '500ms';
alter table only public.pull_request_window_facts enable row level security;
create policy dispatch_every_row on public.pull_request_window_facts using (true);
create policy dispatch_read_login on public.pull_request_window_facts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_window_facts', true) and (select public.dispatch_reads_table('pull_request_window_facts', true)));
