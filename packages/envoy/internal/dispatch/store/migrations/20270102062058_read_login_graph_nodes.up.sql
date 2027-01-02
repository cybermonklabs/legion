-- The read login may not read graph_nodes while its rules are on.
set local lock_timeout = '500ms';
alter table only public.graph_nodes enable row level security;
create policy dispatch_every_row on public.graph_nodes using (true);
create policy dispatch_read_login on public.graph_nodes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('graph_nodes', false) and (select public.dispatch_reads_table('graph_nodes', false)));
