-- The read login may not read doc_settlements_pending while its rules are on.
set local lock_timeout = '500ms';
alter table only public.doc_settlements_pending enable row level security;
create policy dispatch_every_row on public.doc_settlements_pending using (true);
create policy dispatch_read_login on public.doc_settlements_pending as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('doc_settlements_pending', false) and (select public.dispatch_reads_table('doc_settlements_pending', false)));
