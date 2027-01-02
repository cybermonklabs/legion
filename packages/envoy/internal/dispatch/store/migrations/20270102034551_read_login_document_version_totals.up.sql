-- The read login may not read document_version_totals while its rules are on.
set local lock_timeout = '500ms';
alter table only public.document_version_totals enable row level security;
create policy dispatch_every_row on public.document_version_totals using (true);
create policy dispatch_read_login on public.document_version_totals as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('document_version_totals', false) and (select public.dispatch_reads_table('document_version_totals', false)));
