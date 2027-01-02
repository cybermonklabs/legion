-- The read login may not read message_block_refs while its rules are on.
set local lock_timeout = '500ms';
alter table only public.message_block_refs enable row level security;
create policy dispatch_every_row on public.message_block_refs using (true);
create policy dispatch_read_login on public.message_block_refs as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('message_block_refs', false) and (select public.dispatch_reads_table('message_block_refs', false)));
