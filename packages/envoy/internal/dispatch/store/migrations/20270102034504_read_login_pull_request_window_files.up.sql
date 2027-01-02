-- The read login may not read pull_request_window_files while a project is private or being made private.
set local lock_timeout = '500ms';
alter table only public.pull_request_window_files enable row level security;
create policy dispatch_every_row on public.pull_request_window_files using (true);
create policy dispatch_read_login on public.pull_request_window_files as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('pull_request_window_files', true) and (select public.dispatch_reads_table('pull_request_window_files', true)));
