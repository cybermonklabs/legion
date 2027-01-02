-- The read login may not read text_trees while its rules are on.
set local lock_timeout = '500ms';
lock table only public.text_trees, only public.text_trees_legacy in access exclusive mode nowait;
alter table only public.text_trees enable row level security;
create policy dispatch_every_row on public.text_trees using (true);
create policy dispatch_read_login on public.text_trees as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('text_trees', false) and (select public.dispatch_reads_table('text_trees', false)));
alter table only public.text_trees_legacy enable row level security;
create policy dispatch_every_row on public.text_trees_legacy using (true);
create policy dispatch_read_login on public.text_trees_legacy as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('text_trees', false) and (select public.dispatch_reads_table('text_trees', false)));
