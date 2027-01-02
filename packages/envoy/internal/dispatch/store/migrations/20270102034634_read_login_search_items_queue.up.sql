-- The read login may not read search_items_queue while a project is private or being made private.
set local lock_timeout = '500ms';
alter table only public.search_items_queue enable row level security;
create policy dispatch_every_row on public.search_items_queue using (true);
create policy dispatch_read_login on public.search_items_queue as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('search_items_queue', true) and (select public.dispatch_reads_table('search_items_queue', true)));
