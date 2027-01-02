-- The read login may not read backlink_counts while a project is private or being made private.
set local lock_timeout = '500ms';
alter table only public.backlink_counts enable row level security;
create policy dispatch_every_row on public.backlink_counts using (true);
create policy dispatch_read_login on public.backlink_counts as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('backlink_counts', true) and (select public.dispatch_reads_table('backlink_counts', true)));
