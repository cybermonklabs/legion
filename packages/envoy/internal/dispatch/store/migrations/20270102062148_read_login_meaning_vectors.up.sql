-- The read login may not read meaning_vectors while its rules are on.
set local lock_timeout = '500ms';
lock table only public.meaning_vectors, only public.meaning_vectors_default in access exclusive mode nowait;
alter table only public.meaning_vectors enable row level security;
create policy dispatch_every_row on public.meaning_vectors using (true);
create policy dispatch_read_login on public.meaning_vectors as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors', false) and (select public.dispatch_reads_table('meaning_vectors', false)));
alter table only public.meaning_vectors_default enable row level security;
create policy dispatch_every_row on public.meaning_vectors_default using (true);
create policy dispatch_read_login on public.meaning_vectors_default as restrictive for select to dispatch_reader, dispatch_row_limited
  using (public.dispatch_reads_table_planned('meaning_vectors', false) and (select public.dispatch_reads_table('meaning_vectors', false)));
