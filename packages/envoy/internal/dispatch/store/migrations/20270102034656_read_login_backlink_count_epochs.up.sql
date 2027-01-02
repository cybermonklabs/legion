-- The read login may not read backlink_count_epochs while its rules are on.
set local lock_timeout = '500ms';
alter table only public.backlink_count_epochs enable row level security;
create policy dispatch_every_row on public.backlink_count_epochs using (true);
create policy dispatch_read_login on public.backlink_count_epochs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('backlink_count_epochs', false) and (select public.dispatch_reads_table('backlink_count_epochs', false)));
