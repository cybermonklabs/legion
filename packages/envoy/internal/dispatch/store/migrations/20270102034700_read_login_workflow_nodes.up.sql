-- The read login may not read workflow_nodes while its rules are on.
set local lock_timeout = '500ms';
alter table only public.workflow_nodes enable row level security;
create policy dispatch_every_row on public.workflow_nodes using (true);
create policy dispatch_read_login on public.workflow_nodes as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('workflow_nodes', false) and (select public.dispatch_reads_table('workflow_nodes', false)));
