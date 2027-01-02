-- The read login may not read doc_compaction_owed while a project is private or being made private.
set local lock_timeout = '500ms';
alter table only public.doc_compaction_owed enable row level security;
create policy dispatch_every_row on public.doc_compaction_owed using (true);
create policy dispatch_read_login on public.doc_compaction_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('doc_compaction_owed', true) and (select public.dispatch_reads_table('doc_compaction_owed', true)));
