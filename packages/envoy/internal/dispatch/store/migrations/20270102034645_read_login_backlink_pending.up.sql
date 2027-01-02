-- The read login may not read backlink_pending while a project is private or being made private.
set local lock_timeout = '500ms';
alter table only public.backlink_pending enable row level security;
create policy dispatch_every_row on public.backlink_pending using (true);
create policy dispatch_read_login on public.backlink_pending as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('backlink_pending', true) and (select public.dispatch_reads_table('backlink_pending', true)));
